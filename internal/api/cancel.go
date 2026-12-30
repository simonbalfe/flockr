package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
)

type activeRunHandle struct {
	runID    string
	threadID string
	cancel   context.CancelFunc
	reply    *runReply
}

func (s *Server) registerActiveRun(agentID, runID, threadID string, cancel context.CancelFunc, reply *runReply) {
	s.activeRunsMu.Lock()
	defer s.activeRunsMu.Unlock()
	if s.activeRuns == nil {
		s.activeRuns = map[string]activeRunHandle{}
	}
	s.activeRuns[agentID] = activeRunHandle{
		runID:    runID,
		threadID: threadID,
		cancel:   cancel,
		reply:    reply,
	}
}

func (s *Server) unregisterActiveRun(agentID, runID string) {
	s.activeRunsMu.Lock()
	defer s.activeRunsMu.Unlock()
	if h, ok := s.activeRuns[agentID]; ok && h.runID == runID {
		delete(s.activeRuns, agentID)
	}
}

func (s *Server) cancelActiveRun(agentID string) (string, bool) {
	s.activeRunsMu.Lock()
	h, ok := s.activeRuns[agentID]
	if ok {
		delete(s.activeRuns, agentID)
	}
	s.activeRunsMu.Unlock()
	if !ok {
		return "", false
	}
	h.reply.stop()
	if h.cancel != nil {
		h.cancel()
	}
	if s.DBOS != nil && h.runID != "" {
		_ = dbos.CancelWorkflow(s.DBOS, h.runID)
	}
	h.reply.saveStopped()
	s.emitAGUI(AGUIEvent{
		Type:     AGUIEventRunFinished,
		ThreadID: h.threadID,
		RunID:    h.runID,
		AgentID:  agentID,
		Outcome:  &AGUIOutcome{Type: "cancelled"},
	})
	return h.runID, true
}

func (s *Server) handleCancelAgentRun(w http.ResponseWriter, r *http.Request) {
	agentID := strings.TrimSpace(r.PathValue("id"))
	if agentID == "" {
		http.Error(w, "agent id is required", http.StatusBadRequest)
		return
	}
	runID, cancelled := s.cancelActiveRun(agentID)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"agent_id":  agentID,
		"run_id":    runID,
		"cancelled": cancelled,
	})
}
