package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/simonbalfe/flockr/pkg/docs"
)

const connectorViaHeader = "X-Flockr-Via"

type connectorTransport struct{}

func (connectorTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(connectorViaHeader, "connector")
	return http.DefaultTransport.RoundTrip(r)
}

func (s *Server) handleSuggestSkill(w http.ResponseWriter, r *http.Request) {
	var in docs.Suggestion
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, mcpMaxSkillBytes)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	path, err := docs.Suggest(r.Context(), s.PGPool, in)
	if err != nil {
		writeSkillErr(w, err)
		return
	}
	s.emit("docs")
	writeJSON(w, http.StatusOK, map[string]any{"path": path, "status": docs.SuggestionWaiting})
}

func (s *Server) handleDecideSkill(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(connectorViaHeader) != "" {
			writeErr(w, http.StatusForbidden, fmt.Errorf("agents cannot approve or decline skill suggestions through connectors"))
			return
		}
		var in struct {
			Path string `json:"path"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		out, err := docs.Decide(r.Context(), s.PGPool, in.Path, approve)
		if err != nil {
			writeSkillErr(w, err)
			return
		}
		s.emit("docs")
		writeJSON(w, http.StatusOK, map[string]any{"status": out.Status, "version": out.Version})
	}
}

func writeSkillErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, docs.ErrStaleBase):
		writeErr(w, http.StatusConflict, err)
	case errors.Is(err, docs.ErrBadPublish):
		writeErr(w, http.StatusBadRequest, err)
	default:
		writeErr(w, http.StatusInternalServerError, err)
	}
}
