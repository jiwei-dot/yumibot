package proxy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/oauth"
	"github.com/jiwei-dot/yumibot/internal/gateway/pool"
	"github.com/jiwei-dot/yumibot/internal/gateway/store"
	"github.com/jiwei-dot/yumibot/internal/modelcatalog"
)

const (
	modelTTL        = 15 * time.Minute
	failureCooldown = 30 * time.Second
	discoverTimeout = 20 * time.Second
	maxModelBytes   = 2 << 20
)

type modelCache struct {
	server  *Server
	ctx     context.Context
	cancel  context.CancelFunc
	stop    func() bool
	wg      sync.WaitGroup
	mu      sync.Mutex
	entries map[contract.EngineKind]*modelEntry
}

type modelEntry struct {
	models     []modelcatalog.ModelOption
	hasModels  bool
	expires    time.Time
	retryAfter time.Time
	loading    chan struct{}
}

// WarmModels starts discovery once the worker is configured. The server
// lifetime also bounds later refreshes, independently of HTTP requests.
func (s *Server) WarmModels(ctx context.Context) {
	c := s.models
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stop != nil || c.ctx.Err() != nil || ctx.Err() != nil {
		return
	}
	c.stop = context.AfterFunc(ctx, c.cancel)
	c.wg.Go(func() {
		engines, err := s.pool.AvailableEngines(s.workerReady)
		if err != nil {
			log.Print("gateway: model warmup unavailable")
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		now := time.Now()
		for _, engine := range engines {
			c.refreshLocked(engine, c.entryLocked(engine), now)
		}
	})
}

func (c *modelCache) close() {
	// Serialize cancellation with starting work so Wait sees every refresh,
	// including those detached by invalidate.
	c.mu.Lock()
	if c.stop != nil {
		c.stop()
	}
	c.cancel()
	c.mu.Unlock()
	c.wg.Wait()
}

// Account replacement can move a credential between engines. Detach all
// entries, including any outstanding fetches, without blocking on providers.
func (c *modelCache) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.entries)
}

// Only omit genuinely cold engines. A missing key tells sandboxd to make
// a synchronous discovery request, even during a provider outage.
func (c *modelCache) snapshot(engines []contract.EngineKind) map[contract.EngineKind][]modelcatalog.ModelOption {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	out := make(map[contract.EngineKind][]modelcatalog.ModelOption)
	for _, engine := range engines {
		e := c.entries[engine]
		if e == nil {
			continue
		}
		if e.hasModels {
			out[engine] = e.models
			c.refreshLocked(engine, e, now)
		} else if now.Before(e.retryAfter) {
			out[engine] = []modelcatalog.ModelOption{}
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

func (c *modelCache) entryLocked(engine contract.EngineKind) *modelEntry {
	if c.entries == nil {
		c.entries = make(map[contract.EngineKind]*modelEntry)
	}
	e := c.entries[engine]
	if e == nil {
		e = new(modelEntry)
		c.entries[engine] = e
	}
	return e
}

// Reserve the flight before starting the goroutine. Startup, snapshots and
// individual reads all share the same flight with explicit refreshes.
func (c *modelCache) refreshLocked(engine contract.EngineKind, e *modelEntry, now time.Time) {
	if now.Before(e.expires) || now.Before(e.retryAfter) || e.loading != nil || c.ctx.Err() != nil {
		return
	}
	e.loading = make(chan struct{})
	c.wg.Go(func() {
		ctx, cancel := context.WithTimeout(c.ctx, discoverTimeout)
		defer cancel()
		c.fetch(ctx, engine, e)
	})
}

func (c *modelCache) get(ctx context.Context, engine contract.EngineKind, refresh bool) []modelcatalog.ModelOption {
	c.mu.Lock()
	e := c.entryLocked(engine)
	now := time.Now()
	if !refresh && (e.hasModels || now.Before(e.retryAfter)) {
		c.refreshLocked(engine, e, now)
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
		defer c.mu.Unlock()
		if c.entries[engine] != e {
			return nil
		}
		return e.models
	}
	e.loading = make(chan struct{})
	c.mu.Unlock()
	return c.fetch(ctx, engine, e)
}

func (c *modelCache) fetch(ctx context.Context, engine contract.EngineKind, e *modelEntry) []modelcatalog.ModelOption {
	models, err := c.server.discoverModels(ctx, engine)
	if err != nil && ctx.Err() == nil {
		// Underlying storage or transport errors may include sensitive details.
		log.Printf("gateway: %v engine=%s", errDiscovery, engine)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	defer close(e.loading)
	e.loading = nil
	if c.entries[engine] != e {
		return nil
	}
	if err != nil {
		e.retryAfter = time.Now().Add(failureCooldown)
	} else {
		e.models, e.hasModels = models, true
		e.expires = time.Now().Add(modelTTL)
		e.retryAfter = time.Time{}
	}
	return e.models
}

var errDiscovery = errors.New("model discovery failed")
var errDSHRejected = errors.New("DeepSeek account rejected")

func (s *Server) discoverModels(ctx context.Context, engine contract.EngineKind) ([]modelcatalog.ModelOption, error) {
	accounts, err := s.db.Accounts(engine)
	if err != nil {
		return nil, err
	}
	// Preserve priority within each auth kind without advancing rotation.
	var slot *store.Account
	var subscriptions, keys []store.Account
	now := time.Now()
	for _, a := range accounts {
		if engine == contract.EngineAntigravity && a.Auth == contract.AuthOAuthSubscription {
			if slot == nil && pool.EligibleWorker(a, now, s.workerReady) {
				slot = &a
			}
			continue
		}
		if !pool.Eligible(a, now) || s.guard.Validate(a.BaseURL) != nil {
			continue
		}
		if a.Auth == contract.AuthOAuthSubscription {
			subscriptions = append(subscriptions, a)
		} else {
			keys = append(keys, a)
		}
	}
	httpAccounts := append(subscriptions, keys...)
	if slot == nil && len(httpAccounts) == 0 {
		return nil, nil
	}
	var models []modelcatalog.ModelOption
	var slotErr, httpErr error
	var wg sync.WaitGroup
	if slot != nil {
		wg.Go(func() {
			list, err := s.worker.Discover(ctx, s.slotDir(*slot))
			slotErr = err
			for _, m := range list {
				models = append(models, modelcatalog.ModelOption{ID: m.ID, Name: m.Name, Efforts: m.Efforts, DefaultEffort: m.DefaultEffort})
			}
		})
	}
	var remote []modelcatalog.ModelOption
	httpCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, a := range httpAccounts {
		remote, httpErr = s.httpModels(httpCtx, a)
		if !errors.Is(httpErr, errDSHRejected) {
			break
		}
	}
	wg.Wait()
	if (slot == nil || slotErr != nil) && (len(httpAccounts) == 0 || httpErr != nil) {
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
	cred, err := s.oauth.Credential(ctx, a, "")
	if err != nil {
		return nil, err
	}
	req, err := modelsRequest(ctx, a, cred)
	if err != nil {
		return nil, err
	}
	var models []modelcatalog.ModelOption
	remaining := int64(maxModelBytes)
	for range 32 {
		resp, err := s.client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK && a.Engine != contract.EngineDSH {
			resp.Body.Close()
			return nil, errDiscovery
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, remaining+1))
		resp.Body.Close()
		remaining -= int64(len(body))
		if err != nil || remaining < 0 {
			return nil, errDiscovery
		}
		if a.Engine == contract.EngineDSH {
			if reason := pool.ClassifyDSH(resp.StatusCode, body); reason != pool.Other {
				if err := s.pool.Fail(a, reason, resp.Header.Get("Retry-After")); err != nil {
					return nil, err
				}
				return nil, errDSHRejected
			}
			if resp.StatusCode != http.StatusOK {
				return nil, errDiscovery
			}
			return dshModels(body)
		}
		var page modelPage
		if json.Unmarshal(body, &page) != nil {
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
		case "deepseek":
			parts[i] = "DeepSeek"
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

func dshModels(body []byte) ([]modelcatalog.ModelOption, error) {
	var page struct {
		Data []struct {
			ID           string          `json:"id"`
			Name         string          `json:"name"`
			Capabilities json.RawMessage `json:"api_capabilities"`
			Input        json.RawMessage `json:"input_modalities"`
			Output       json.RawMessage `json:"output_modalities"`
			Requirements json.RawMessage `json:"client_requirements"`
			Effort       json.RawMessage `json:"effort"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &page) != nil || page.Data == nil {
		return nil, errDiscovery
	}
	var models []modelcatalog.ModelOption
	seen := make(map[string]bool)
	for _, row := range page.Data {
		if seen[row.ID] || !dshMessages(row.ID, row.Capabilities) ||
			!dshModalities(row.Input, "text", "image") || !dshModalities(row.Output, "text") {
			continue
		}
		if row.Requirements != nil {
			var requirements *struct {
				Harness struct {
					MinVersion string `json:"min_version"`
				} `json:"deepseek-harness"`
			}
			if json.Unmarshal(row.Requirements, &requirements) != nil || requirements == nil || !dshCompatible(requirements.Harness.MinVersion) {
				continue
			}
		}
		seen[row.ID] = true
		m := modelcatalog.ModelOption{ID: row.ID, Name: cmp.Or(strings.TrimSpace(row.Name), modelName(row.ID))}
		m.Efforts, m.DefaultEffort = dshEfforts(row.Effort)
		models = append(models, m)
	}
	return models, nil
}

func dshMessages(id string, raw json.RawMessage) bool {
	// Older listings omit capabilities for the two built-in models.
	if raw == nil || string(raw) == "null" {
		return id == "deepseek-flash" || id == "deepseek-v4-pro"
	}
	var caps struct {
		Messages map[string]any `json:"anthropic_messages"`
	}
	return json.Unmarshal(raw, &caps) == nil && caps.Messages != nil
}

func dshModalities(raw json.RawMessage, supported ...string) bool {
	if raw == nil || string(raw) == "null" {
		return true // Defaults to text for both input and output.
	}
	var modalities []string
	return json.Unmarshal(raw, &modalities) == nil && slices.ContainsFunc(modalities, func(m string) bool {
		return slices.Contains(supported, m)
	})
}

func dshEfforts(raw json.RawMessage) ([]string, string) {
	supported := []string{"off", "low", "high", "max"}
	var effort struct {
		Levels  []any `json:"supported_levels"`
		Default any   `json:"default_level"`
	}
	var levels []string
	if raw != nil && json.Unmarshal(raw, &effort) == nil {
		for _, value := range effort.Levels {
			level, _ := value.(string)
			level = strings.ToLower(strings.TrimSpace(level))
			if slices.Contains(supported, level) && !slices.Contains(levels, level) {
				levels = append(levels, level)
			}
		}
	}
	if len(levels) == 0 {
		// The harness advertises these for Messages models without effort metadata.
		return supported, "high"
	}
	def, _ := effort.Default.(string)
	def = strings.ToLower(strings.TrimSpace(def))
	if !slices.Contains(levels, def) {
		def = ""
	}
	return levels, def
}

var dshVersion = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)

// SemVer orders numeric identifiers numerically, before text. A release
// follows all prereleases of the same major, minor and patch.
func dshCompatible(minimum string) bool {
	if minimum == "" {
		return true
	}
	want, have := dshVersion.FindStringSubmatch(minimum), dshVersion.FindStringSubmatch(oauth.DSHVersion)
	if want == nil || have == nil {
		return false
	}
	numeric := func(s string) bool { return strings.Trim(s, "0123456789") == "" }
	compare := func(x, y string) int {
		switch {
		case numeric(x) && numeric(y):
			return cmp.Or(cmp.Compare(len(x), len(y)), strings.Compare(x, y))
		case numeric(x):
			return -1
		case numeric(y):
			return 1
		}
		return strings.Compare(x, y)
	}
	pre := strings.Split(want[4], ".")
	for _, part := range pre {
		if len(part) > 1 && part[0] == '0' && numeric(part) {
			return false
		}
	}
	if order := slices.CompareFunc(want[1:4], have[1:4], compare); order != 0 {
		return order < 0
	}
	return have[4] == "" || want[4] != "" && slices.CompareFunc(pre, strings.Split(have[4], "."), compare) <= 0
}
