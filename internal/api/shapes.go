package api

import (
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
)

const electricExposeHeaders = "electric-handle, electric-offset, electric-schema, electric-cursor, electric-up-to-date, electric-chunk-last-offset, electric-expired-handle"

var allowedShapeTables = map[string]struct{}{
	"actors.agents":        {},
	"actors.threads":       {},
	"actors.runs":          {},
	"actors.messages":      {},
	"actors.boards":        {},
	"actors.board_members": {},
	"actors.board_posts":   {},
	"work.issues":          {},
	"work.comments":        {},
	"work.decisions":       {},
}

var allowedShapeQueryParams = map[string]struct{}{
	"table":                 {},
	"offset":                {},
	"handle":                {},
	"live":                  {},
	"live_sse":              {},
	"experimental_live_sse": {},
	"cursor":                {},
	"expired_handle":        {},
	"log":                   {},
	"cache-buster":          {},
	"where":                 {},
	"columns":               {},
	"replica":               {},
}

func isAllowedShapeQueryKey(k string) bool {
	if _, ok := allowedShapeQueryParams[k]; ok {
		return true
	}
	if strings.HasPrefix(k, "params[") && strings.HasSuffix(k, "]") {
		return true
	}
	if strings.HasPrefix(k, "subset__") {
		return true
	}
	return false
}

func (s *Server) electricBaseURL() string {
	if u := strings.TrimSpace(s.ElectricURL); u != "" {
		return u
	}
	return strings.TrimSpace(os.Getenv("ELECTRIC_URL"))
}

func (s *Server) electricSecret() string {
	if sec := strings.TrimSpace(s.ElectricSecret); sec != "" {
		return sec
	}
	return strings.TrimSpace(os.Getenv("ELECTRIC_SECRET"))
}

func (s *Server) handleShapes(w http.ResponseWriter, r *http.Request) {
	table := strings.TrimSpace(r.URL.Query().Get("table"))
	if table == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("table query parameter is required"))
		return
	}
	if _, ok := allowedShapeTables[table]; !ok {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("table %q is not allowed", table))
		return
	}

	rawBase := s.electricBaseURL()
	if rawBase == "" {
		writeErr(w, http.StatusServiceUnavailable, fmt.Errorf("ELECTRIC_URL is not configured"))
		return
	}
	target, err := url.Parse(rawBase)
	if err != nil || target.Scheme == "" || target.Host == "" {
		writeErr(w, http.StatusInternalServerError, fmt.Errorf("invalid ELECTRIC_URL"))
		return
	}

	outQuery := url.Values{}
	for k, vals := range r.URL.Query() {
		if !isAllowedShapeQueryKey(k) {
			continue
		}
		for _, v := range vals {
			outQuery.Add(k, v)
		}
	}
	outQuery.Set("table", table)
	if sec := s.electricSecret(); sec != "" {
		outQuery.Set("secret", sec)
	}

	upstreamPath := strings.TrimRight(target.Path, "/") + "/v1/shape"

	proxy := &httputil.ReverseProxy{
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = target.Scheme
			pr.Out.URL.Host = target.Host
			pr.Out.URL.Path = upstreamPath
			pr.Out.URL.RawPath = ""
			pr.Out.URL.RawQuery = outQuery.Encode()
			pr.Out.Host = target.Host
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Access-Control-Allow-Origin")
			resp.Header.Del("Access-Control-Allow-Methods")
			resp.Header.Del("Access-Control-Allow-Headers")
			resp.Header.Del("Access-Control-Allow-Credentials")
			resp.Header.Set("Access-Control-Expose-Headers", electricExposeHeaders)
			resp.Header.Set("X-Accel-Buffering", "no")
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, proxyErr error) {
			if req.Context().Err() != nil {
				return
			}
			writeErr(rw, http.StatusBadGateway, fmt.Errorf("electric upstream error: %w", proxyErr))
		},
	}

	proxy.ServeHTTP(w, r)
}
