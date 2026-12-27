package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/oauth"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
)

func codeAssist(a store.Account) bool {
	return a.Engine == contract.EngineGemini && a.Auth == contract.AuthOAuthSubscription &&
		strings.TrimRight(a.BaseURL, "/") == oauth.CodeAssistURL
}

func (s *Server) assistRequest(ctx context.Context, a store.Account, c store.Credential, method string, body any) (*http.Response, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, oauth.CodeAssistURL+"/v1internal:"+method, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if method == "streamGenerateContent" {
		req.URL.RawQuery = "alt=sse"
		req.Header.Set("Accept", "text/event-stream")
	}
	applyCredential(req, a, c)
	return s.client.Do(req)
}

// Resolve an existing entitlement only. Do not enroll users into a tier or
// allow a sandbox to select the project that pays for a generation.
func (s *Server) assistProject(ctx context.Context, a store.Account, c store.Credential) (string, *http.Response, error) {
	metadata := map[string]string{"ideType": "IDE_UNSPECIFIED", "platform": "PLATFORM_UNSPECIFIED", "pluginType": "GEMINI"}
	body := map[string]any{"metadata": metadata}
	if project := os.Getenv("GATEWAY_GEMINI_PROJECT_ID"); project != "" {
		body["cloudaicompanionProject"] = project
		metadata["duetProject"] = project
	}
	resp, err := s.assistRequest(ctx, a, c, "loadCodeAssist", body)
	if err != nil || resp.StatusCode != http.StatusOK {
		return "", resp, err
	}
	var result struct {
		Project string `json:"cloudaicompanionProject"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result) != nil {
		return "", resp, nil
	}
	return result.Project, resp, nil
}

func (s *Server) generateGemini(ctx context.Context, call inference, a store.Account, c store.Credential) (*http.Response, error) {
	// route has already limited the model and method to geminiPath.
	_, suffix, _ := strings.Cut(call.path, "/models/")
	model, method, _ := strings.Cut(suffix, ":")
	if method == "countTokens" {
		var input struct {
			Contents json.RawMessage `json:"contents"`
		}
		if err := json.Unmarshal(call.body, &input); err != nil {
			return nil, err
		}
		return s.assistRequest(ctx, a, c, method, map[string]any{"request": map[string]any{
			"model": "models/" + model, "contents": input.Contents,
		}})
	}
	project, lookup, err := s.assistProject(ctx, a, c)
	if err != nil || lookup.StatusCode >= 400 {
		return lookup, err // use normal 401 rotation, quota handling and redaction
	}
	lookup.Body.Close()
	if project == "" {
		return nil, errors.New("no Gemini Code Assist project")
	}
	resp, err := s.assistRequest(ctx, a, c, method, map[string]any{
		"model": model, "project": project, "user_prompt_id": call.request.ID, "request": json.RawMessage(call.body),
	})
	if err != nil || resp.StatusCode != http.StatusOK {
		return resp, err
	}
	// Unwrap before metering and scrubbing. Keep the same Gemini wire
	// format for both API keys and subscriptions, including streaming.
	reader := &assistReader{ReadCloser: resp.Body}
	if method == "streamGenerateContent" {
		resp.Header.Set("Content-Type", "text/event-stream")
		reader.events = bufio.NewScanner(resp.Body)
		reader.events.Buffer(nil, MaxBodyBytes)
	}
	resp.Body = reader
	return resp, nil
}

type assistReader struct {
	io.ReadCloser
	events  *bufio.Scanner
	pending []byte
	done    bool
}

func (r *assistReader) Read(p []byte) (int, error) {
	for len(r.pending) == 0 {
		if r.done {
			return 0, io.EOF
		}
		var data []byte
		if r.events == nil {
			r.done = true
			var err error
			data, err = io.ReadAll(io.LimitReader(r.ReadCloser, MaxBodyBytes+1))
			if err != nil {
				return 0, err
			}
			if len(data) > MaxBodyBytes {
				return 0, errors.New("oversized Gemini response")
			}
		} else {
			if !r.events.Scan() {
				if err := r.events.Err(); err != nil {
					return 0, err
				}
				return 0, io.EOF
			}
			line, ok := bytes.CutPrefix(r.events.Bytes(), []byte("data:"))
			if !ok {
				continue
			}
			data = bytes.TrimSpace(line)
			if bytes.Equal(data, []byte("[DONE]")) {
				r.pending, r.done = []byte("data: [DONE]\n\n"), true
				break
			}
		}
		var envelope struct {
			Response json.RawMessage `json:"response"`
		}
		if json.Unmarshal(data, &envelope) != nil || len(envelope.Response) == 0 || envelope.Response[0] != '{' {
			return 0, errors.New("invalid Gemini response")
		}
		r.pending = envelope.Response
		if r.events != nil {
			r.pending = append(append([]byte("data: "), r.pending...), '\n', '\n')
		}
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}
