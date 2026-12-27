package archcheck

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/engine"
	"github.com/jiwei-dot/yumibot/internal/gateway/pricing"
	"github.com/jiwei-dot/yumibot/internal/modelcatalog"
	"github.com/jiwei-dot/yumibot/internal/store"
)

func harnessSource(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func harnessGo(t *testing.T, path string) *ast.File {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, "internal", path), nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func harnessFunc(t *testing.T, file *ast.File, name string) *ast.BlockStmt {
	t.Helper()
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == name {
			return fn.Body
		}
	}
	t.Fatalf("missing function %s", name)
	return nil
}

func harnessValue(t *testing.T, file *ast.File, name string) ast.Expr {
	t.Helper()
	for n := range ast.Preorder(file) {
		if v, ok := n.(*ast.ValueSpec); ok && len(v.Names) == 1 && v.Names[0].Name == name && len(v.Values) == 1 {
			return v.Values[0]
		}
	}
	t.Fatalf("missing initializer for %s", name)
	return nil
}

func engineConstants(t *testing.T) map[string]string {
	names := make(map[string]string)
	for n := range ast.Preorder(harnessGo(t, "contract/domain.go")) {
		v, ok := n.(*ast.ValueSpec)
		if !ok || v.Type == nil || types.ExprString(v.Type) != "EngineKind" {
			continue
		}
		if len(v.Values) != 1 || len(v.Names) != 1 {
			t.Fatalf("expected a single EngineKind constant for %s", v.Names[0])
		}
		lit, ok := v.Values[0].(*ast.BasicLit)
		if !ok {
			t.Fatalf("expected string literal for %s", v.Names[0])
		}
		value, err := strconv.Unquote(lit.Value)
		if err != nil || value == "" || names[value] != "" {
			t.Fatalf("invalid or duplicate EngineKind %s", lit.Value)
		}
		names[value] = v.Names[0].Name
	}
	return names
}

// Restrict the checks to the declarations that establish support. A reference
// in credential sealing, for example, cannot satisfy account validation.
func gatewayHarnesses(t *testing.T) map[string]map[string]bool {
	t.Helper()
	oauth, ok := harnessValue(t, harnessGo(t, "gateway/oauth/providers.go"), "defaults").(*ast.CompositeLit)
	if !ok {
		t.Fatal("expected OAuth defaults map literal")
	}
	account := harnessFunc(t, harnessGo(t, "gateway/store/accounts.go"), "PutAccount")
	proxy := harnessGo(t, "gateway/proxy/proxy.go")
	probe := harnessGo(t, "gateway/proxy/probe.go")
	checks := map[string]map[string]bool{
		"oauth defaults": {}, "store PutAccount": {}, "proxy route": {}, "models.go": {}, "probe.go": {}, "pricing.go": {},
	}
	for _, elem := range oauth.Elts {
		key := elem.(*ast.KeyValueExpr).Key
		checks["oauth defaults"][types.ExprString(key)] = true
	}
	for n := range ast.Preorder(account) {
		sw, ok := n.(*ast.SwitchStmt)
		if !ok || sw.Tag == nil || types.ExprString(sw.Tag) != "a.Engine" {
			continue
		}
		for _, stmt := range sw.Body.List {
			c := stmt.(*ast.CaseClause)
			if len(c.Body) == 0 { // accepted engines fall through to the rest of PutAccount
				for _, expr := range c.List {
					checks["store PutAccount"][types.ExprString(expr)] = true
				}
			}
		}
	}
	for n := range ast.Preorder(harnessFunc(t, proxy, "route")) {
		if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) > 0 {
			checks["proxy route"][types.ExprString(ret.Results[0])] = true
		}
	}
	collect := func(layer string, node ast.Node) {
		for n := range ast.Preorder(node) {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				checks[layer][types.ExprString(sel)] = true
			}
		}
	}
	collect("models.go", harnessGo(t, "gateway/proxy/models.go"))
	collect("probe.go", probe)
	for n := range ast.Preorder(harnessFunc(t, harnessGo(t, "gateway/pricing/pricing.go"), "Lookup")) {
		sw, ok := n.(*ast.SwitchStmt)
		if !ok || sw.Tag == nil || types.ExprString(sw.Tag) != "engine" {
			continue
		}
		for _, stmt := range sw.Body.List {
			for _, expr := range stmt.(*ast.CaseClause).List {
				checks["pricing.go"][types.ExprString(expr)] = true
			}
		}
	}
	// Probe checks some providers through predicates defined in proxy.go.
	for n := range ast.Preorder(probe) {
		if call, ok := n.(*ast.CallExpr); ok {
			if fn, ok := call.Fun.(*ast.Ident); ok && strings.HasSuffix(fn.Name, "Backend") {
				collect("probe.go", harnessFunc(t, proxy, fn.Name))
			}
		}
	}
	return checks
}

// Read the actual JSON schema. The server matrix also exercises tools/list
// with a live root lease.
func delegateEngines(t *testing.T) []string {
	call, ok := harnessValue(t, harnessGo(t, "control/mcp_handler.go"), "tools").(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		t.Fatal("expected JSON schema in control.tools")
	}
	raw, err := strconv.Unquote(types.ExprString(call.Args[0]))
	if err != nil {
		t.Fatal(err)
	}
	var tools []struct {
		Name        string
		InputSchema struct {
			Properties map[string]struct{ Enum []string }
		}
	}
	if err := json.Unmarshal([]byte(raw), &tools); err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == "delegate_task" {
			return tool.InputSchema.Properties["engine"].Enum
		}
	}
	t.Fatal("missing delegate_task schema")
	return nil
}

func TestHarnessCompletenessMatrix(t *testing.T) {
	engines := modelcatalog.Engines()
	if len(engines) == 0 {
		t.Fatal("empty modelcatalog.Engines()")
	}
	var want []string
	for _, eng := range engines {
		if eng == "" || eng == "auto" || slices.Contains(want, string(eng)) {
			t.Fatalf("invalid or duplicate engine %q", eng)
		}
		want = append(want, string(eng))
	}
	slices.Sort(want)
	parity := func(layer string, got []string) {
		t.Helper()
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", layer, got, want)
		}
	}
	names := engineConstants(t)
	if len(names) != len(engines) {
		t.Errorf("contract EngineKind constants %v differ from catalog %v", names, engines)
	}
	parity("AutoEngineOrder", store.DefaultRuntimeSettings().AutoEngineOrder)
	enum := delegateEngines(t)
	if !slices.Contains(enum, "auto") || len(enum) != len(engines)+1 {
		t.Errorf("expected auto and each engine once in delegate_task, got %v", enum)
	}
	parity("delegate_task", slices.DeleteFunc(enum, func(s string) bool { return s == "auto" }))

	for _, web := range []struct{ path, declaration, entry string }{
		{"api/types.ts", `export\s+type\s+Engine\s*=\s*((?:\s*\|?\s*["'][\w-]+["'])+)`, `["']([\w-]+)["']`},
		{"components/providers/providers.ts", `export\s+const\s+providers\b[^=]*=\s*\[([^\]]*)\]`, `\bengine\s*:\s*["']([\w-]+)["']`},
		{"components/providers/ProviderIcons.tsx", `export\s+const\s+providerIcons\b[^=]*=\s*\{([^}]*)\}`, `(?:^|,)\s*["']?([\w-]+)["']?\s*:`},
	} {
		src := harnessSource(t, "web/src/"+web.path)
		src = regexp.MustCompile(`(?ms)/\*.*?\*/|^\s*//[^\n]*`).ReplaceAllString(src, "")
		body := regexp.MustCompile(web.declaration).FindStringSubmatch(src)
		if body == nil {
			t.Errorf("%s: missing engine declaration", web.path)
			continue
		}
		var got []string
		for _, match := range regexp.MustCompile(web.entry).FindAllStringSubmatch(body[1], -1) {
			got = append(got, match[1])
		}
		parity(web.path, got)
	}

	registry := engine.NewRegistry()
	gateway := gatewayHarnesses(t)
	docker := strings.ReplaceAll(harnessSource(t, "docker/Dockerfile.sandbox"), "\\\n", " ")
	install := regexp.MustCompile(`(?m)^RUN\s+npm\s+install\s+[^&\n]+`).FindString(docker)
	for _, eng := range engines {
		t.Run(string(eng), func(t *testing.T) {
			runner, _, err := registry.Resolve("", string(eng))
			if err != nil || runner == nil || runner.Kind() != eng {
				t.Errorf("registry.Resolve(%q) returned %T, %v", eng, runner, err)
			}
			name := names[string(eng)]
			if name == "" {
				t.Errorf("missing EngineKind constant for %q", eng)
			}
			for layer, covered := range gateway {
				if !covered["contract."+name] {
					t.Errorf("gateway %s missing contract.%s", layer, name)
				}
			}
			if eng == contract.EngineAntigravity {
				return // ACP worker has its own image.
			}
			if !credentialDir.MatchString("." + string(eng)) {
				t.Errorf("credentialDir must cover .%s", eng)
			}
			pkg := regexp.QuoteMeta(string(eng))
			if eng == contract.EngineClaude {
				pkg = "claude-code"
			}
			if !regexp.MustCompile(`/` + pkg + `@[^\s]+`).MatchString(install) {
				t.Errorf("Dockerfile.sandbox missing npm install for %s", eng)
			}
		})
	}
}

func TestNoHardcodedEngineSubsets(t *testing.T) {
	body := harnessFunc(t, harnessGo(t, "control/orchestrator_test.go"), "TestCapabilityPolicyAndDelegation")
	for n := range ast.Preorder(body) {
		loop, ok := n.(*ast.RangeStmt)
		if !ok || types.ExprString(loop.X) != "modelcatalog.Engines()" {
			continue
		}
		for stmt := range ast.Preorder(loop.Body) {
			if call, ok := stmt.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Delegate" {
					return
				}
			}
		}
	}
	t.Fatal("TestCapabilityPolicyAndDelegation must delegate to every engine in modelcatalog.Engines()")
}

// TestSelectableModelsHavePricing ensures every selectable model across all
// engines in harness fixtures and live provider catalogs maps to an explicit,
// non-zero entry in internal/gateway/pricing.
func TestSelectableModelsHavePricing(t *testing.T) {
	// Parse selectable model fixtures directly from harness_matrix_test.go so new
	// harness models cannot drift from the built-in pricing table.
	matrixSrc := harnessSource(t, "internal/server/harness_matrix_test.go")
	entryRe := regexp.MustCompile(`contract\.(Engine\w+)\s*:\s*\{modelcatalog\.ModelOption\{ID:\s*"([^"]+)"`)
	names := engineConstants(t)
	byConst := make(map[string]contract.EngineKind, len(names))
	for val, constName := range names {
		byConst[constName] = contract.EngineKind(val)
	}
	checkedEngines := make(map[contract.EngineKind]bool)
	assertPriced := func(engine contract.EngineKind, modelID string) {
		t.Helper()
		r, known := pricing.Lookup(engine, modelID)
		if !known {
			t.Errorf("selectable model %s:%s is missing from internal/gateway/pricing (known=false)", engine, modelID)
		}
		if r.Input <= 0 || r.Output <= 0 {
			t.Errorf("selectable model %s:%s has invalid pricing rates %+v", engine, modelID, r)
		}
		if res := pricing.EstimateReserve(engine, modelID, pricing.AccountMeta{Auth: contract.AuthOAuthSubscription}); res <= 0 {
			t.Errorf("selectable model %s:%s has non-positive reserve %d", engine, modelID, res)
		}
		checkedEngines[engine] = true
	}
	for _, m := range entryRe.FindAllStringSubmatch(matrixSrc, -1) {
		eng, ok := byConst[m[1]]
		if !ok {
			t.Fatalf("unknown engine constant %s in harness_matrix_test.go", m[1])
		}
		assertPriced(eng, m[2])
	}
	// Verify every live-discovered selectable model family across all engines,
	// including cross-hosted Claude models under Antigravity.
	for eng, models := range map[contract.EngineKind][]string{
		contract.EngineClaude:      {"claude-opus-4-6", "claude-sonnet-4-6", "claude-haiku-4-5"},
		contract.EngineCodex:       {"gpt-6.3-astra", "gpt-6.2-sol", "gpt-6.1-terra", "gpt-6-luna", "gpt-5.6-luna", "gpt-5.4", "gpt-5.4-mini"},
		contract.EngineAntigravity: {"gemini-4-neon", "gemini-4-carbon", "gemini-helium", "gemini-4-hydrogen", "gemini-pro-orchestrator-neon", "gemini-pro-orchestrator", "claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-4-5"},
		contract.EngineGrok:        {"grok-4.7", "grok-4.3-reasoning", "grok-4-fast"},
		contract.EngineDSH:         {"deepseek-flash", "deepseek-v4-pro", "deepseek-chat", "deepseek-reasoner"},
	} {
		for _, id := range models {
			assertPriced(eng, id)
		}
	}
	for _, eng := range modelcatalog.Engines() {
		if !checkedEngines[eng] {
			t.Errorf("engine %s had no selectable models verified against pricing", eng)
		}
	}
}
