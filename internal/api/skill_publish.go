package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/simonbalfe/flockr/pkg/docs"
)

const (
	skillPublishTokenName = "FLOCKR_PUBLISH_TOKEN"
	connectorViaHeader    = "X-Flockr-Via"
)

type connectorTransport struct{}

func (connectorTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(connectorViaHeader, "connector")
	return http.DefaultTransport.RoundTrip(r)
}

func (s *Server) handlePublishSkill(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(connectorViaHeader) != "" {
		writeErr(w, http.StatusForbidden, fmt.Errorf("agents cannot publish skills through connectors"))
		return
	}
	token := s.resolveSecretValue(skillPublishTokenName)
	given := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if token == "" || subtle.ConstantTimeCompare([]byte(given), []byte(token)) != 1 {
		writeErr(w, http.StatusForbidden, fmt.Errorf("publishing a skill needs Simon's approval: nothing was written. Leave the change in the project fork and ask Simon to publish it"))
		return
	}
	var in struct {
		Name        string            `json:"name"`
		Category    string            `json:"category"`
		BaseVersion int32             `json:"base_version"`
		Files       map[string]string `json:"files"`
		Message     string            `json:"message"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, mcpMaxSkillBytes)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	doc, err := docs.Publish(r.Context(), s.PGPool, docs.PublishInput{
		Name:        in.Name,
		Category:    in.Category,
		BaseVersion: in.BaseVersion,
		Files:       in.Files,
		Author:      "simon",
		Message:     in.Message,
	})
	switch {
	case errors.Is(err, docs.ErrStaleBase):
		writeErr(w, http.StatusConflict, err)
	case errors.Is(err, docs.ErrBadPublish):
		writeErr(w, http.StatusBadRequest, err)
	case err != nil:
		writeErr(w, http.StatusInternalServerError, err)
	default:
		s.emit("docs")
		writeJSON(w, http.StatusOK, map[string]any{"path": doc.Path, "version": doc.Version})
	}
}

func (s *Server) resolveConnectorSecret(name string) string {
	if strings.EqualFold(strings.TrimSpace(name), skillPublishTokenName) {
		return ""
	}
	return s.resolveSecretValue(name)
}
