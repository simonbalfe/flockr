package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

type EventHub struct {
	mu   sync.Mutex
	subs map[chan string]struct{}
}

func (h *EventHub) Subscribe() chan string {
	ch := make(chan string, 256)
	h.mu.Lock()
	if h.subs == nil {
		h.subs = make(map[chan string]struct{})
	}
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *EventHub) Unsubscribe(ch chan string) {
	h.mu.Lock()
	delete(h.subs, ch)
	close(ch)
	h.mu.Unlock()
}

func (h *EventHub) broadcastRaw(payload string) {
	h.mu.Lock()
	for ch := range h.subs {
		select {
		case ch <- payload:
		default:
		}
	}
	h.mu.Unlock()
}

func (h *EventHub) Broadcast(topic string) {
	raw, err := json.Marshal(map[string]string{"topic": topic})
	if err != nil {
		return
	}
	h.broadcastRaw(string(raw))
}

func (h *EventHub) BroadcastPayload(v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	h.broadcastRaw(string(raw))
}

const (
	AGUIEventRunStarted         = "RUN_STARTED"
	AGUIEventRunFinished        = "RUN_FINISHED"
	AGUIEventRunError           = "RUN_ERROR"
	AGUIEventTextMessageStart   = "TEXT_MESSAGE_START"
	AGUIEventTextMessageContent = "TEXT_MESSAGE_CONTENT"
	AGUIEventTextMessageEnd     = "TEXT_MESSAGE_END"
	AGUIEventTextMessageReset   = "TEXT_MESSAGE_RESET"
	AGUIEventToolCallStart      = "TOOL_CALL_START"
	AGUIEventToolCallArgs       = "TOOL_CALL_ARGS"
	AGUIEventToolCallEnd        = "TOOL_CALL_END"
	AGUIEventToolCallResult     = "TOOL_CALL_RESULT"
	AGUIEventStepStarted        = "STEP_STARTED"
	AGUIEventStepFinished       = "STEP_FINISHED"
)

type AGUIOutcome struct {
	Type string `json:"type"`
}

type AGUIEvent struct {
	Type            string       `json:"type"`
	Timestamp       int64        `json:"timestamp"`
	ThreadID        string       `json:"threadId,omitempty"`
	RunID           string       `json:"runId,omitempty"`
	AgentID         string       `json:"agentId,omitempty"`
	MessageID       string       `json:"messageId,omitempty"`
	Role            string       `json:"role,omitempty"`
	Delta           string       `json:"delta,omitempty"`
	ToolCallID       string       `json:"toolCallId,omitempty"`
	ToolCallName     string       `json:"toolCallName,omitempty"`
	ParentToolCallID string       `json:"parentToolCallId,omitempty"`
	StepName         string       `json:"stepName,omitempty"`
	ParentMessageID  string       `json:"parentMessageId,omitempty"`
	Content         string       `json:"content,omitempty"`
	Message         string       `json:"message,omitempty"`
	Code            string       `json:"code,omitempty"`
	Outcome         *AGUIOutcome `json:"outcome,omitempty"`
}

func (s *Server) emit(topic string) {
	s.events.Broadcast(topic)
}

func (s *Server) emitAGUI(ev AGUIEvent) {
	if ev.Timestamp == 0 {
		ev.Timestamp = time.Now().UnixMilli()
	}
	s.events.BroadcastPayload(ev)
}

func (s *Server) handleV1Events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	ch := s.events.Subscribe()
	defer s.events.Unsubscribe(ch)

	_, _ = fmt.Fprintf(w, "data: {\"topic\":\"connected\"}\n\n")
	flusher.Flush()

	keepalive := time.NewTicker(25 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case payload, open := <-ch:
			if !open {
				return
			}
			_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
			flusher.Flush()
		case <-keepalive.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}
