// Package archcheck enforces the YumiBot boundaries against the source tree.
package archcheck

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	root   = "../.."
	module = "github.com/jiwei-dot/yumibot/"
)

func goList(t *testing.T, args ...string) []byte {
	t.Helper()
	cmd := exec.Command("go", append([]string{"list"}, args...)...)
	cmd.Dir = root
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list %v: %v", args, err)
	}
	return out
}

func under(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, dir+"/")
}

func controlPlane(path string) bool {
	for _, name := range []string{"control", "server", "store", "sandbox", "engine", "auth", "policy", "modelcatalog", "fsroot", "localbridge"} {
		if under(path, module+"internal/"+name) {
			return true
		}
	}
	return false
}

func TestPackageDependencyMatrix(t *testing.T) {
	const (
		contract = module + "internal/contract"
		gateway  = module + "internal/gateway"
		runner   = module + "cmd/turn-runner"
		sandboxd = module + "cmd/sandboxd"
		gatewayd = module + "cmd/gatewayd"
	)
	std := make(map[string]bool)
	for _, path := range strings.Fields(string(goList(t, "std"))) {
		std[path] = true
	}
	dec := json.NewDecoder(bytes.NewReader(goList(t, "-json", "./...")))
	for dec.More() {
		var pkg struct {
			ImportPath                         string
			Imports, TestImports, XTestImports []string
		}
		if err := dec.Decode(&pkg); err != nil {
			t.Fatal(err)
		}
		path := pkg.ImportPath
		for _, dep := range slices.Concat(pkg.Imports, pkg.TestImports, pkg.XTestImports) {
			switch {
			case under(path, contract) && !std[dep],
				(controlPlane(path) || under(path, sandboxd)) && under(dep, gateway),
				(under(path, gateway) || under(path, gatewayd)) && controlPlane(dep) &&
					!(path == gateway+"/proxy" && dep == module+"internal/modelcatalog"),
				(under(path, runner) || under(path, module+"internal/modelcatalog")) && !std[dep] && dep != contract:
				t.Errorf("%s must not import %s", path, dep)
			}
		}
	}
}

func scanSources(t *testing.T, dir string, check func(string, []byte)) {
	t.Helper()
	err := fs.WalkDir(os.DirFS(root), dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch path {
			case ".git", "data", "web/node_modules", "web/dist":
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !(strings.HasSuffix(path, ".go") ||
			strings.HasPrefix(entry.Name(), "Dockerfile") ||
			strings.HasSuffix(path, ".sh")) {
			return nil
		}
		src, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return err
		}
		check(path, src)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// inspectCalls recognizes aliases and dot imports of os.
func inspectCalls(t *testing.T, path string, src []byte, check func(token.Position, *ast.CallExpr, string)) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	osName := ""
	for _, imp := range file.Imports {
		if name, _ := strconv.Unquote(imp.Path.Value); name == "os" {
			osName = "os"
			if imp.Name != nil {
				osName = imp.Name.Name
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var osFunc string
		switch fn := ast.Unparen(call.Fun).(type) {
		case *ast.SelectorExpr:
			if id, ok := fn.X.(*ast.Ident); ok && id.Name == osName {
				osFunc = fn.Sel.Name
			}
		case *ast.Ident:
			if osName == "." {
				osFunc = fn.Name
			}
		}
		check(fset.Position(call.Pos()), call, osFunc)
		return true
	})
}

// Follow simple local declarations backwards only, avoiding reference cycles.
func initializer(id *ast.Ident) ast.Expr {
	if id.Obj == nil {
		return nil
	}
	var values []ast.Expr
	switch d := id.Obj.Decl.(type) {
	case *ast.AssignStmt:
		values = d.Rhs
	case *ast.ValueSpec:
		values = d.Values
	}
	if len(values) == 1 && values[0].End() <= id.Pos() {
		return values[0]
	}
	return nil
}

// Accept direct Project calls and local bindings of their results. Checking
// the argument prevents an unrelated Project call from blessing a raw write.
func projected(expr ast.Expr) bool {
	switch v := ast.Unparen(expr).(type) {
	case *ast.CallExpr:
		fn, ok := v.Fun.(*ast.SelectorExpr)
		return ok && fn.Sel.Name == "Project"
	case *ast.Ident:
		return projected(initializer(v))
	case *ast.SelectorExpr:
		return projected(v.X)
	case *ast.IndexExpr:
		return projected(v.X)
	}
	return false
}

func TestSingleEntryPoints(t *testing.T) {
	scanSources(t, "internal/server", func(path string, src []byte) {
		if !strings.HasSuffix(path, ".go") {
			return
		}
		inspectCalls(t, path, src, func(pos token.Position, call *ast.CallExpr, osFunc string) {
			// Dynamic paths cannot be proven outside the workspace in a source check.
			if osFunc == "Open" || osFunc == "OpenFile" {
				if lit, ok := call.Args[0].(*ast.BasicLit); ok {
					name, _ := strconv.Unquote(lit.Value)
					if filepath.IsAbs(name) && !strings.Contains(strings.ToLower(name), "workspace") {
						return
					}
				}
				t.Errorf("%s: use internal/fsroot instead of os.%s", pos, osFunc)
			}
			if fn, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && fn.Sel.Name == "WriteJSON" {
				if len(call.Args) != 1 || !projected(call.Args[0]) {
					t.Errorf("%s: WriteJSON requires an internal/policy.Project result", pos)
				}
			}
		})
	})
}

// Check both link arguments, including paths assembled with filepath.Join.
func credentialPath(expr ast.Expr, pattern *regexp.Regexp) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.BasicLit:
			found = found || pattern.MatchString(v.Value)
		case *ast.Ident:
			if init := initializer(v); init != nil && !found {
				found = credentialPath(init, pattern)
			}
		}
		return !found
	})
	return found
}

var credentialDir = regexp.MustCompile(`\.(codex|claude|grok|dsh)\b`)

func TestDSHCredentialDirectory(t *testing.T) {
	for _, tc := range []struct {
		args   string
		banned bool
	}{
		{`creds, "sessions"`, true},
		{`"sessions", filepath.Join(home, ".dsh", "sessions")`, true},
		{`filepath.Join(home, ".local", "share", "yumibot", "dsh-sessions"), "sessions"`, false},
	} {
		src := `package fixture
import "os"
func link() {
	creds := filepath.Join(home, ".dsh")
	os.Symlink(` + tc.args + `)
}`
		found := false
		inspectCalls(t, "fixture.go", []byte(src), func(_ token.Position, call *ast.CallExpr, osFunc string) {
			if osFunc == "Symlink" {
				found = credentialPath(call, credentialDir)
			}
		})
		if found != tc.banned {
			t.Errorf("incorrect credential directory detection for %s", tc.args)
		}
	}
}

func TestZeroHackBan(t *testing.T) {
	banned := regexp.MustCompile(`--disallowed[-]tools|NOPASSWD\s*:\s*ALL|\bx11vnc\b[^\n]*-nopw\b|\b0[oO]?_?7_?7_?7\b|host[_]login`)
	scanSources(t, ".", func(path string, src []byte) {
		// Shell and Docker commands may span several physical lines.
		lines := bytes.ReplaceAll(src, []byte("\\\n"), []byte(" "))
		if match := banned.Find(lines); match != nil {
			t.Errorf("%s: forbidden pattern %q", path, match)
		}
		if strings.HasSuffix(path, ".go") && credentialDir.Match(src) {
			inspectCalls(t, path, src, func(pos token.Position, call *ast.CallExpr, osFunc string) {
				if osFunc == "Symlink" && credentialPath(call, credentialDir) {
					t.Errorf("%s: forbidden credential directory symlink", pos)
				}
			})
		}
	})
}

func TestNoLegacyV2Artifacts(t *testing.T) {
	for _, path := range []string{
		"deploy/zeno.env.example",
		"deploy/zeno.service",
		"scripts/deploy-public.sh",
		"docker/guest-agent",
		"internal/server/dist",
	} {
		if _, err := os.Lstat(filepath.Join(root, path)); err == nil {
			t.Errorf("legacy v2 artifact must be removed: %s", path)
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}

	for path, banned := range map[string][]string{
		"scripts/smoke-check.sh": {"/healthz", "/readyz", "Zeno v2"},
		"docker-compose.yml":     {"GATEWAY_GEMINI_"},
		"cmd/sandboxd/main.go":   {"zeno.db"},
		"internal/auth/auth.go":  {"zeno_session"},
		"go.mod":                 {"agent-sandbox"},
	} {
		src, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		for _, term := range banned {
			if bytes.Contains(src, []byte(term)) {
				t.Errorf("%s: remove legacy reference %q", path, term)
			}
		}
	}
}
