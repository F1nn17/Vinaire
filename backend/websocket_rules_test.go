package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
)

// A WebSocket outlives its request, so every endpoint that accepts one watches the session (internal/stream/guard.go;
// Roadmap Phase 162: the provisioning log did not). The rule, on the syntax tree: WebSockets are accepted only in
// internal/stream, and a function that makes an Upgrader also calls newStreamGuard(...), which re-asks the cluster about
// the caller's rights (Roadmap Phase 171). Two have no right of their own and are named: the live updates check each
// event, and watching a provisioning run needed no Kubernetes right. What it cannot see: that the guard's context is what stops the writing — each
// endpoint's own test holds that — and upgrades that a reverse proxy passes through (/proxy/ into a pod).
func TestEveryWebSocketEndpointHasASessionGuard(t *testing.T) {
	endpoints := 0
	for path, lines := range goSources(t) {
		f, err := parser.ParseFile(token.NewFileSet(), path, strings.Join(lines, "\n"), 0)
		if err != nil {
			t.Fatal(err)
		}
		name := ""
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			switch {
			case p == "github.com/gorilla/websocket":
				name = "websocket"
				if imp.Name != nil {
					name = imp.Name.Name
				}
			case strings.Contains(p, "websocket") && !strings.HasPrefix(p, "k8s.io/"):
				t.Errorf("%s: another WebSocket library (%s): this rule knows gorilla/websocket only", path, p)
			}
		}
		if name == "" {
			continue
		}
		if name == "." {
			t.Errorf("%s: gorilla/websocket is dot-imported: this rule can't follow it", path)
			continue
		}
		for _, decl := range f.Decls {
			if !usesSelector(decl, name, "Upgrader", "Upgrade") {
				continue
			}
			fn, isFunc := decl.(*ast.FuncDecl)
			if !isFunc || !strings.HasPrefix(path, "internal/stream/") {
				t.Errorf("%s: a WebSocket is accepted outside a function of internal/stream", path)
				continue
			}
			endpoints++
			switch fn.Name.Name {
			case "ServeWS", "ServeProvision":
				if !callsWith(fn, "newGuard", "sessionAlive") && !callsWith(fn, "newGuardReason", "streamCheck") {
					t.Errorf("%s: %s accepts a WebSocket without a session guard: it would outlive sign-out, revoke and expiry",
						path, fn.Name.Name)
				}
			default:
				if !callsWithRights(fn) {
					t.Errorf("%s: %s accepts a WebSocket without newStreamGuard and the rights it was opened with: it would outlive the session or those rights",
						path, fn.Name.Name)
				}
			}
		}
	}
	if endpoints < 5 {
		t.Errorf("found %d WebSocket endpoints, expected the 5 known ones", endpoints)
	}
}

func usesSelector(root ast.Node, pkg string, names ...string) bool {
	found := false
	ast.Inspect(root, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == pkg {
				for _, want := range names {
					found = found || sel.Sel.Name == want
				}
			}
		}
		return true
	})
	return found
}

// callsWithRights says whether root calls newStreamGuard with at least one right after its eight other arguments.
func callsWithRights(root ast.Node) bool {
	found := false
	ast.Inspect(root, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "newStreamGuard" && len(c.Args) > 8 {
				found = true
			}
		}
		return true
	})
	return found
}

// callsWith says whether root calls fn with a call of arg among its arguments.
func callsWith(root ast.Node, fn, arg string) bool {
	calls := func(n ast.Node, name string) (*ast.CallExpr, bool) {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return nil, false
		}
		id, ok := c.Fun.(*ast.Ident)
		return c, ok && id.Name == name
	}
	found := false
	ast.Inspect(root, func(n ast.Node) bool {
		if c, ok := calls(n, fn); ok {
			for _, a := range c.Args {
				if _, ok := calls(a, arg); ok {
					found = true
				}
			}
		}
		return true
	})
	return found
}
