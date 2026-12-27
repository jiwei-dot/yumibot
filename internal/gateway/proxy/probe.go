package proxy

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/oauth"
	"github.com/jiwei/agent-sandbox/internal/gateway/pool"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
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
	if a.Engine == contract.EngineAntigravity && a.Auth == contract.AuthOAuthSubscription {
		if s.flows.AntigravityReady(a) {
			result.OK, result.StatusCode, result.Message = true, http.StatusOK, "Antigravity slot ready"
		}
		return
	}
	c, err := s.oauth.Credential(ctx, a, "")
	if err != nil {
		return
	}
	req, err := modelsRequest(ctx, a, c)
	if err != nil {
		return
	}
	resp, err := s.client.Do(req)
	if err != nil {
		result.Message = "connection failed"
		return
	}
	defer resp.Body.Close()
	result.StatusCode = resp.StatusCode
	if a.Engine == contract.EngineDSH && resp.StatusCode == http.StatusOK {
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxModelBytes+1))
		if err != nil {
			result.Message = "connection failed"
			return
		}
		if len(body) > maxModelBytes {
			result.Message = "upstream rejected probe"
			return
		}
		if pool.ClassifyDSH(resp.StatusCode, body) == pool.Unauthorized {
			result.Message = "authentication failed"
			return
		}
		if _, err := dshModels(body); err != nil {
			result.Message = "upstream rejected probe"
			return
		}
	}
	switch resp.StatusCode {
	case 200, 400, 404, 405:
		if (codexBackend(a) || grokBackend(a) || a.Engine == contract.EngineAntigravity || a.Engine == contract.EngineDSH) && resp.StatusCode != 200 {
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

func modelsRequest(ctx context.Context, a store.Account, c store.Credential) (*http.Request, error) {
	path := "/v1/models"
	if a.Engine == contract.EngineDSH {
		path = "/models"
	} else if a.Engine == contract.EngineAntigravity {
		path = "/v1beta/models"
	}
	endpoint := upstreamURL(a, path)
	if codexBackend(a) {
		endpoint += "?client_version=" + codexVersion
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if a.Engine == contract.EngineClaude {
		req.Header.Set("Anthropic-Version", "2023-06-01")
	} else if a.Engine == contract.EngineDSH {
		req.Header.Set("User-Agent", "deepseek-harness/"+oauth.DSHVersion)
	}
	req.Header.Set("Accept", "application/json")
	applyCredential(req, a, c)
	return req, nil
}
