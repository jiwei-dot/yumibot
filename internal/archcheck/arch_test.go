// Package archcheck enforces the YumiBot boundaries against the source tree.
package archcheck

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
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
	module = "github.com/jiwei/agent-sandbox/"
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
	for _, name := range []string{"control", "server", "store", "sandbox", "engine", "auth", "policy", "fsroot"} {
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
				(under(path, gateway) || under(path, gatewayd)) && controlPlane(dep),
				under(path, runner) && !std[dep] && dep != contract:
				t.Errorf("%s must not import %s", path, dep)
			}
		}
	}
}

// TODO(W2-1): remove once legacy v2 files are deleted
// Pin content as well as paths so even in-place rewrites get checked.
var legacyV2Allowlist = map[string]string{
	"docker/Dockerfile.sandbox":           "3d061d07d03ee23c7ae6235118a3debf786fa19d09b7126759d00ca7a00b7219",
	"docker/entrypoint.sh":                "eac661500a57fe6a7cee5ff173570e7636fe7949bd42cf500de17b4b4159f7ba",
	"internal/engine/claude.go":           "fb645857442b1a3b8af2a35a4f17d831202d22ec7bf9727f931d2052cbccfd62",
	"internal/engine/codex.go":            "982ef7dfca14c0eb1c553ea1c36a2bb19c152c15b654a78049699280360dcea7",
	"internal/engine/grok.go":             "444e113925e215db6d10124b5f2bfb9aebb0427b5f26b20af18d80fa769bbc67",
	"internal/model/types.go":             "4e9129a554c56d806208a30dfe286fedc9b9b2c4588bb0b74e429332839948e3",
	"internal/sandbox/docker.go":          "232e191388967f9ce2b6ba21e54c5417eb32e0122e13c632106939f30413e934",
	"internal/server/sandbox_handlers.go": "be12ce6566c6455aed0a76325e8d9ac17226199c148588a51e96117221331116",
	"internal/server/thread_handlers.go":  "a5ff033a3085f092a340e40e8989f84009c1d6013f902b57288b459513429a5b",
}

func scanSources(t *testing.T, dir string, check func(string, []byte)) {
	t.Helper()
	err := fs.WalkDir(os.DirFS(root), dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch path {
			case ".git", "data", "web/node_modules", "web/dist", "internal/server/dist", "internal/archcheck":
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !(strings.HasSuffix(path, ".go") ||
			strings.HasPrefix(entry.Name(), "Dockerfile") ||
			(strings.HasPrefix(path, "docker/") && strings.HasSuffix(path, ".sh"))) {
			return nil
		}
		src, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return err
		}
		if hash, ok := legacyV2Allowlist[path]; ok && fmt.Sprintf("%x", sha256.Sum256(src)) == hash {
			return nil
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

func TestZeroHackBan(t *testing.T) {
	banned := regexp.MustCompile(`--disallowed-tools|NOPASSWD\s*:\s*ALL|\bx11vnc\b[^\n]*-nopw\b|\b0[oO]?_?7_?7_?7\b|host_login`)
	credentialDir := regexp.MustCompile(`\.(codex|claude|grok)\b`)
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
