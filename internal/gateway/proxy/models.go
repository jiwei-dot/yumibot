package proxy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/pool"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
	"github.com/jiwei/agent-sandbox/internal/modelcatalog"
)

const modelTTL = 5 * time.Minute

type modelCache struct {
	server  *Server
	mu      sync.Mutex
	entries map[contract.EngineKind]*modelEntry
}

type modelEntry struct {
	models  []modelcatalog.ModelOption
	expires time.Time
	loading chan struct{}
}

// Account replacement can move a credential between engines. Detach all
// entries, including any outstanding fetches, without blocking on providers.
func (c *modelCache) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.entries)
}

// Bundle warm entries with the scheduler's availability check. A missing
// engine still needs a normal discovery request, including stale fallback.
func (c *modelCache) snapshot(engines []contract.EngineKind) map[contract.EngineKind][]modelcatalog.ModelOption {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	out := make(map[contract.EngineKind][]modelcatalog.ModelOption)
	for _, engine := range engines {
		if e := c.entries[engine]; e != nil && now.Before(e.expires) {
			out[engine] = e.models
		}
	}
	return out
}

func (c *modelCache) serve(w http.ResponseWriter, r *http.Request) {
	engine := contract.EngineKind(r.PathValue("engine"))
	if !slices.Contains(modelcatalog.Engines(), engine) {
		http.Error(w, "unknown engine", http.StatusBadRequest)
		return
	}
	models := c.get(r.Context(), engine, r.URL.Query().Get("refresh") == "1")
	if models == nil {
		models = []modelcatalog.ModelOption{}
	}
	reply(w, map[string]any{"models": models}, nil)
}

func (c *modelCache) get(ctx context.Context, engine contract.EngineKind, refresh bool) []modelcatalog.ModelOption {
	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[contract.EngineKind]*modelEntry)
	}
	e := c.entries[engine]
	if e == nil {
		e = new(modelEntry)
		c.entries[engine] = e
	}
	if !refresh && time.Now().Before(e.expires) {
		models := e.models
		c.mu.Unlock()
		return models
	}
	if done := e.loading; done != nil {
		c.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return nil
		}
		c.mu.Lock()
	} else {
		e.loading = make(chan struct{})
		c.mu.Unlock()
		models, err := c.server.discoverModels(ctx, engine)
		c.mu.Lock()
		close(e.loading)
		e.loading = nil
		if err == nil {
			e.models, e.expires = models, time.Now().Add(modelTTL)
		}
	}
	defer c.mu.Unlock()
	if c.entries[engine] != e {
		return nil
	}
	return e.models
}

var errDiscovery = errors.New("model discovery failed")

func (s *Server) discoverModels(ctx context.Context, engine contract.EngineKind) ([]modelcatalog.ModelOption, error) {
	accounts, err := s.db.Accounts(engine)
	if err != nil {
		return nil, err
	}
	// Take the first eligible account of each kind in priority order,
	// without advancing the inference scheduler's rotation.
	var slot, httpAccount *store.Account
	now := time.Now()
	for _, a := range accounts {
		if engine == contract.EngineAntigravity && a.Auth == contract.AuthOAuthSubscription {
			if slot == nil && a.Status == store.Healthy && !a.CooldownUntil.After(now) && s.flows.AntigravityReady(a) {
				slot = &a
			}
			continue
		}
		if !pool.Eligible(a, now) || s.guard.Validate(a.BaseURL) != nil {
			continue
		}
		if a.Auth == contract.AuthOAuthSubscription {
			httpAccount = &a
			break
		}
		if httpAccount == nil {
			httpAccount = &a
		}
	}
	if slot == nil && httpAccount == nil {
		return nil, nil
	}
	var models []modelcatalog.ModelOption
	var slotErr, httpErr error
	var wg sync.WaitGroup
	if slot != nil {
		wg.Go(func() {
			list, err := s.flows.DiscoverModels(ctx, *slot)
			slotErr = err
			for _, m := range list {
				models = append(models, modelcatalog.ModelOption{ID: m.ID, Name: m.Name, Efforts: m.Efforts, DefaultEffort: m.DefaultEffort})
			}
		})
	}
	var remote []modelcatalog.ModelOption
	if httpAccount != nil {
		remote, httpErr = s.httpModels(ctx, *httpAccount)
	}
	wg.Wait()
	if (slot == nil || slotErr != nil) && (httpAccount == nil || httpErr != nil) {
		return nil, errDiscovery
	}
	// Apply the same ID rules on both sides of C1 and merge duplicate IDs.
	p, err := modelcatalog.Compose(engine, append(models, remote...), modelcatalog.ProviderModelSettings{})
	return p.Models, err
}

type upstreamModel struct {
	ID          string            `json:"id"`
	Slug        string            `json:"slug"`
	Name        string            `json:"name"`
	DisplayName string            `json:"display_name"`
	GeminiName  string            `json:"displayName"`
	Methods     []string          `json:"supportedGenerationMethods"`
	Visibility  string            `json:"visibility"`
	Priority    int               `json:"priority"`
	Levels      []json.RawMessage `json:"supported_reasoning_levels"`
	Default     string            `json:"default_reasoning_level"`
	Tiers       []json.RawMessage `json:"service_tiers"`
	SpeedTiers  []json.RawMessage `json:"additional_speed_tiers"`
	Fast        bool              `json:"fast_mode"`
	Legacy      bool              `json:"legacy"`
	Reasoning   bool              `json:"reasoning"`
}

type modelPage struct {
	Models []upstreamModel `json:"models"`
	Data   []upstreamModel `json:"data"`
	Next   string          `json:"nextPageToken"`
	More   bool            `json:"has_more"`
	Last   string          `json:"last_id"`
}

func (s *Server) httpModels(ctx context.Context, a store.Account) ([]modelcatalog.ModelOption, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cred, err := s.oauth.Credential(ctx, a, "")
	if err != nil {
		return nil, err
	}
	req, err := modelsRequest(ctx, a, cred)
	if err != nil {
		return nil, err
	}
	var models []modelcatalog.ModelOption
	remaining := int64(2 << 20)
	for range 32 {
		resp, err := s.client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, errDiscovery
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, remaining+1))
		resp.Body.Close()
		remaining -= int64(len(body))
		var page modelPage
		if err != nil || remaining < 0 || json.Unmarshal(body, &page) != nil {
			return nil, errDiscovery
		}
		rows := page.Data
		if codexBackend(a) || a.Engine == contract.EngineAntigravity || (a.Engine == contract.EngineGrok && rows == nil) {
			rows = page.Models
		}
		if rows == nil {
			return nil, errDiscovery
		}
		if codexBackend(a) {
			slices.SortStableFunc(rows, func(x, y upstreamModel) int { return cmp.Compare(x.Priority, y.Priority) })
		}
		for _, row := range rows {
			if m, ok := row.option(a); ok {
				models = append(models, m)
			}
		}
		q := req.URL.Query()
		switch {
		case a.Engine == contract.EngineAntigravity && page.Next != "":
			q.Set("pageToken", page.Next)
		case a.Engine == contract.EngineClaude && page.More && page.Last != "":
			q.Set("after_id", page.Last)
		default:
			return models, nil
		}
		req = req.Clone(ctx)
		req.URL.RawQuery = q.Encode()
	}
	return nil, errDiscovery
}

var (
	openAIChat     = regexp.MustCompile(`^(gpt-|chatgpt-|codex(-|$)|o[0-9]+(-|$))`)
	nonChat        = regexp.MustCompile(`embedding|whisper|tts|dall-e|moderation|audio|realtime|image|imagine|video|transcrib|sora`)
	nonGeminiChat  = regexp.MustCompile(`embedding|^aqa$|^imagen|^veo|tts|native-audio`)
	claudeEffort   = regexp.MustCompile(`^claude-(opus-4-[5-8]|sonnet-4-6|(opus|sonnet|mythos|fable)-5|haiku-5-5)(-|$)`)
	claudeExtended = regexp.MustCompile(`^claude-(opus-4-[78]|[a-z]+-5)(-|$)`)
	claudeMedium   = regexp.MustCompile(`^claude-(opus-5-[56]|sonnet-5-6|haiku-5-5)(-|$)`)
	grokReasoning  = regexp.MustCompile(`^grok-(3-mini|[4-9]([.-]|$))`)
)

func (row upstreamModel) option(a store.Account) (modelcatalog.ModelOption, bool) {
	m := modelcatalog.ModelOption{ID: row.ID, Name: row.DisplayName, Legacy: row.Legacy}
	id := strings.ToLower(row.ID)
	switch {
	case codexBackend(a):
		if row.Visibility != "" && row.Visibility != "list" {
			return m, false
		}
		m.ID = cmp.Or(row.Slug, row.ID)
		for _, raw := range row.Levels {
			v := modelToken(raw)
			switch v {
			case "minimal", "low", "medium", "high", "xhigh":
				if !slices.Contains(m.Efforts, v) {
					m.Efforts = append(m.Efforts, v)
				}
			}
		}
		if v := strings.ToLower(strings.TrimSpace(row.Default)); slices.Contains(m.Efforts, v) {
			m.DefaultEffort = v
		}
		m.FastMode = row.Fast
		for _, raw := range append(row.Tiers, row.SpeedTiers...) {
			switch modelToken(raw) {
			case "fast", "priority", "mini":
				m.FastMode = true
			}
		}
	case a.Engine == contract.EngineCodex:
		if !openAIChat.MatchString(id) || nonChat.MatchString(id) {
			return m, false
		}
	case a.Engine == contract.EngineClaude:
		// https://platform.claude.com/docs/en/build-with-claude/effort
		if claudeEffort.MatchString(id) {
			m.Efforts = []string{"low", "medium", "high"}
			if claudeExtended.MatchString(id) {
				m.Efforts = append(m.Efforts, "xhigh")
			}
			if !strings.HasPrefix(id, "claude-opus-4-5") {
				m.Efforts = append(m.Efforts, "max")
			}
			m.DefaultEffort = "high"
			if claudeMedium.MatchString(id) {
				m.DefaultEffort = "medium"
			}
		}
	case a.Engine == contract.EngineGrok:
		if nonChat.MatchString(id) {
			return m, false
		}
		m.Name = cmp.Or(row.Name, row.DisplayName)
		if !strings.Contains(id, "non-reasoning") && (row.Reasoning || strings.Contains(id, "reasoning") || grokReasoning.MatchString(id)) {
			m.Efforts = []string{"low", "medium", "high"}
		}
	case a.Engine == contract.EngineAntigravity:
		m.ID = strings.TrimPrefix(row.Name, "models/")
		if !slices.Contains(row.Methods, "generateContent") || nonGeminiChat.MatchString(strings.ToLower(m.ID)) {
			return m, false
		}
		m.Name = row.GeminiName
	}
	if strings.TrimSpace(m.Name) == "" {
		m.Name = modelName(m.ID)
	}
	return m, true
}

func modelToken(raw json.RawMessage) string {
	var v string
	if json.Unmarshal(raw, &v) != nil {
		var option struct{ Effort, ID, Name string }
		if json.Unmarshal(raw, &option) != nil {
			return ""
		}
		v = cmp.Or(option.Effort, option.ID, option.Name)
	}
	return strings.ToLower(strings.TrimSpace(v))
}

func modelName(id string) string {
	parts := strings.FieldsFunc(id, func(r rune) bool { return r == '-' || r == '_' })
	for i, part := range parts {
		switch strings.ToLower(part) {
		case "gpt":
			parts[i] = "GPT"
		case "chatgpt":
			parts[i] = "ChatGPT"
		case "codex", "grok", "gemini", "claude", "opus", "sonnet", "haiku", "mini", "nano", "pro", "max", "flash", "lite", "turbo", "fast", "reasoning":
			parts[i] = strings.ToUpper(part[:1]) + part[1:]
		}
	}
	name := strings.Join(parts, " ")
	if strings.HasPrefix(name, "GPT ") {
		name = "GPT-" + strings.TrimPrefix(name, "GPT ")
	}
	return name
}
