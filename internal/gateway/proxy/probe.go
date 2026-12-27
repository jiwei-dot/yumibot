package proxy

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

type probeResult struct {
	OK         bool   `json:"ok"`
	StatusCode int    `json:"status_code"`
	LatencyMS  int64  `json:"latency_ms"`
	Message    string `json:"message"`
}

func (s *Server) testAccount(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	a, err := s.db.Account(r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "unknown account", http.StatusNotFound)
		return
	}
	result := probeResult{Message: "credential unavailable"}
	defer func() {
		result.LatencyMS = time.Since(start).Milliseconds()
		reply(w, result, nil)
	}()
	if err != nil || s.guard.Validate(a.BaseURL) != nil {
		result.Message = "account unavailable"
		return
	}
	if a.Engine == contract.EngineAntigravity {
		if s.flows.AntigravityReady(a) {
			result.OK, result.StatusCode, result.Message = true, http.StatusOK, "Antigravity slot ready"
		}
		return
	}
	c, err := s.oauth.Credential(ctx, a, "")
	if err != nil {
		return
	}
	if codeAssist(a) {
		project, resp, err := s.assistProject(ctx, a, c)
		if err != nil {
			result.Message = "connection failed"
			return
		}
		resp.Body.Close()
		result.StatusCode = resp.StatusCode
		result.OK = resp.StatusCode == 200 && project != ""
		if result.OK {
			result.Message = "upstream reachable"
		} else if resp.StatusCode == 401 {
			result.Message = "authentication failed"
		} else {
			result.Message = "Check Gemini Code Assist access and the gateway’s Google Cloud project."
		}
		return
	}
	endpoint := upstreamURL(a, "/v1/models")
	if codexBackend(a) {
		endpoint += "?client_version=" + codexVersion
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return
	}
	if a.Engine == contract.EngineClaude {
		req.Header.Set("Anthropic-Version", "2023-06-01")
	}
	req.Header.Set("Accept", "application/json")
	applyCredential(req, a, c)
	resp, err := s.client.Do(req)
	if err != nil {
		result.Message = "connection failed"
		return
	}
	resp.Body.Close()
	result.StatusCode = resp.StatusCode
	switch resp.StatusCode {
	case 200, 400, 404, 405:
		if codexBackend(a) && resp.StatusCode != 200 {
			result.Message = "upstream rejected probe"
			return
		}
		result.OK = true
		result.Message = "upstream reachable"
	case 401, 403:
		result.Message = "authentication failed"
	default:
		result.Message = "upstream rejected probe"
	}
}
