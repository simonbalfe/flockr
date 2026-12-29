package api

import (
	"context"
	"net/http"
	"os"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/simonbalfe/flockr/internal/traces"
)

const tracesTokenName = "FLOCKR_TRACES_TOKEN"

type TraceSourcesResponse struct {
	Body struct {
		Sources []traces.Source `json:"sources"`
	}
}

func (s *Server) traceStore() traces.Store {
	machine := strings.TrimSpace(os.Getenv("FLOCKR_MACHINE"))
	if machine == "" {
		machine, _ = os.Hostname()
	}
	return traces.Store{Pool: s.PGPool, Machine: machine}
}

func (s *Server) tracesHandler() http.Handler {
	return traces.Handler{Store: s.traceStore(), Token: func() string { return s.resolveSecretValue(tracesTokenName) }}
}

func (s *Server) TracesOnlyHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.Handle("POST "+traces.Path, s.tracesHandler())
	return mux
}

func (s *Server) registerTraceRoutes(api huma.API) {
	huma.Get(api, "/api/v1/spans", func(ctx context.Context, in *ListSpansInput) (*SpansResponse, error) {
		if s.PGPool == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		items, err := s.traceStore().List(ctx, traces.Filter{
			TraceID: strings.TrimSpace(in.TraceID),
			AgentID: strings.TrimSpace(in.AgentID),
			Harness: strings.TrimSpace(in.Harness),
			Machine: strings.TrimSpace(in.Machine),
			Limit:   in.Limit,
		})
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &SpansResponse{}
		out.Body.Spans = items
		return out, nil
	})

	huma.Get(api, "/api/v1/spans/sources", func(ctx context.Context, _ *struct{}) (*TraceSourcesResponse, error) {
		if s.PGPool == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		sources, err := s.traceStore().Sources(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &TraceSourcesResponse{}
		out.Body.Sources = sources
		return out, nil
	})
}
