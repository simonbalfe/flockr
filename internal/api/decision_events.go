package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

const (
	mcpEventsExtension    = "io.modelcontextprotocol/events"
	decisionResolvedEvent = "decision.resolved"
	mcpCodeNotFound       = -32023
	decisionPollEvery     = 5 * time.Second
)

type mcpEventParams struct {
	Name      string `json:"name"`
	Arguments struct {
		ID string `json:"id"`
	} `json:"arguments"`
	Cursor      *string `json:"cursor"`
	HeartbeatMs int64   `json:"heartbeatMs"`
}

type mcpEvent struct {
	EventID   string         `json:"eventId"`
	Name      string         `json:"name"`
	Timestamp time.Time      `json:"timestamp"`
	Data      map[string]any `json:"data"`
	Cursor    string         `json:"cursor,omitempty"`
	Meta      map[string]any `json:"_meta,omitempty"`
}

func mcpEventsList() map[string]any {
	text := map[string]any{"type": "string"}
	return map[string]any{"events": []map[string]any{{
		"name":        decisionResolvedEvent,
		"description": "Fires when the person answers a question in the Decision Inbox. Carries the chosen option. Leave id out to hear about every question.",
		"delivery":    []string{"push", "poll"},
		"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
			"id": map[string]any{"type": "string", "description": "Only this decision, by the id decision_ask returned"},
		}},
		"payloadSchema": map[string]any{"type": "object", "properties": map[string]any{
			"id": text, "title": text, "chosen": text, "resolved_at": map[string]any{"type": "string", "format": "date-time"},
		}},
	}}}
}

func (s *Server) resolvedSince(ctx context.Context, after time.Time, id string) ([]mcpEvent, error) {
	rows, err := s.PGPool.Query(ctx, `SELECT id::text, title, chosen, resolved_at FROM work.decisions
WHERE status = 'resolved' AND resolved_at > $1 AND ($2 = '' OR id::text = $2) ORDER BY resolved_at`, after, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []mcpEvent{}
	for rows.Next() {
		var decision, title, chosen string
		var at time.Time
		if err := rows.Scan(&decision, &title, &chosen, &at); err != nil {
			return nil, err
		}
		cursor := at.UTC().Format(time.RFC3339Nano)
		events = append(events, mcpEvent{
			EventID:   decision + "@" + cursor,
			Name:      decisionResolvedEvent,
			Timestamp: at.UTC(),
			Data:      map[string]any{"id": decision, "title": title, "chosen": chosen, "resolved_at": at.UTC()},
			Cursor:    cursor,
		})
	}
	return events, rows.Err()
}

func (s *Server) eventPosition(ctx context.Context, cursor *string) (time.Time, error) {
	if cursor != nil {
		at, err := time.Parse(time.RFC3339Nano, *cursor)
		if err != nil {
			return at, mcpInvalidParams("cursor is not valid")
		}
		return at, nil
	}
	var now time.Time
	err := s.PGPool.QueryRow(ctx, "SELECT NOW()").Scan(&now)
	return now, err
}

func (s *Server) serveMCPEvents(w http.ResponseWriter, r *http.Request, method string, id, params json.RawMessage) (map[string]any, error) {
	if method == "events/list" {
		return mcpEventsList(), nil
	}
	var in mcpEventParams
	if err := json.Unmarshal(params, &in); err != nil {
		return nil, mcpInvalidParams(err.Error())
	}
	if in.Name != decisionResolvedEvent {
		return nil, &mcpError{Code: mcpCodeNotFound, Message: "unknown event", Data: map[string]any{"kind": "event"}}
	}
	if s.PGPool == nil {
		return nil, fmt.Errorf("DATABASE_URL is not configured")
	}
	since, err := s.eventPosition(r.Context(), in.Cursor)
	if err != nil {
		return nil, err
	}
	if method == "events/poll" {
		events, err := s.resolvedSince(r.Context(), since, in.Arguments.ID)
		if err != nil {
			return nil, err
		}
		if len(events) > 0 {
			since = events[len(events)-1].Timestamp
		}
		return map[string]any{"events": events, "cursor": since.UTC().Format(time.RFC3339Nano), "truncated": false, "hasMore": false, "nextPollMs": decisionPollEvery.Milliseconds()}, nil
	}
	s.streamDecisionEvents(w, r, id, in, since)
	return nil, nil
}

func (s *Server) streamDecisionEvents(w http.ResponseWriter, r *http.Request, id json.RawMessage, in mcpEventParams, since time.Time) {
	every := 30 * time.Second
	if in.HeartbeatMs > 0 {
		every = min(max(time.Duration(in.HeartbeatMs)*time.Millisecond, 5*time.Second), every)
	}
	changes := s.events.Subscribe()
	defer s.events.Unsubscribe(changes)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	meta := map[string]any{"io.modelcontextprotocol/subscriptionId": id}
	stream := &mcpToolStream{w: w}
	send := func(name string, params any) {
		stream.write(map[string]any{"jsonrpc": "2.0", "method": "notifications/events/" + name, "params": params})
	}
	cursor := func() string { return since.UTC().Format(time.RFC3339Nano) }
	send("active", map[string]any{"cursor": cursor(), "truncated": false, "heartbeatMs": every.Milliseconds(), "_meta": meta})
	heartbeat := time.NewTicker(every)
	defer heartbeat.Stop()
	for {
		events, err := s.resolvedSince(r.Context(), since, in.Arguments.ID)
		if err == nil {
			for _, event := range events {
				event.Meta = meta
				send("event", event)
				since = event.Timestamp
			}
		}
		for waiting := true; waiting; {
			select {
			case <-r.Context().Done():
				return
			case <-heartbeat.C:
				send("heartbeat", map[string]any{"cursor": cursor(), "_meta": meta})
				waiting = false
			case change := <-changes:
				waiting = change != decisionsEvent
			}
		}
	}
}
