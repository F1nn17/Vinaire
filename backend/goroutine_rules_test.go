package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// The router's recover middleware covers only a request's own goroutine: a panic in any other one ends the process
// (audit 13, W-2). So every function that runs on a goroutine of Vinaire's — a `go` statement, the function given to
// singleflight's DoChan (which raises its panic again where nothing can recover it) or to context.AfterFunc and
// time.AfterFunc — defers a recover: safego.Recover, or a function of its own that calls recover(). safego.Go does it
// for its caller. What has none is listed here with the reason.
var unrecovered = map[string]string{
	"internal/helm/catalog.go index":             "go refresh: what can panic there, loadIndex, is recovered inside it, so that e.loading is closed",
	"internal/helm/catalog.go Warm":              "go refresh, as above; the ticker itself defers a recover",
	"internal/api/search.go Search":              "only waits and hands out questions; each question recovers in ask",
	"internal/api/configsync.go StartConfigSync": "only a ticker; every pass recovers in reconcileTick",
	"internal/authn/session.go StartJanitor":     "only a ticker; every purge recovers",
	"internal/authn/shared.go StartJanitor":      "only a ticker; every sweep recovers",
	"internal/leader/leader.go Run":              "client-go's leader election, which re-raises a panic by design",
	"main.go main":                               "the HTTP listeners, started once at startup: nothing to serve without them",
}

func defersRecover(body *ast.BlockStmt) bool {
	for _, st := range body.List {
		d, ok := st.(*ast.DeferStmt)
		if !ok {
			continue
		}
		found := false
		ast.Inspect(d.Call, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.Ident:
				found = found || x.Name == "recover"
			case *ast.SelectorExpr:
				if p, ok := x.X.(*ast.Ident); ok && p.Name == "safego" && x.Sel.Name == "Recover" {
					found = true
				}
			}
			return true
		})
		if found {
			return true
		}
	}
	return false
}

func TestEveryGoroutineRecoversAPanic(t *testing.T) {
	used := map[string]bool{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		slash := filepath.ToSlash(path)
		if d.IsDir() {
			// command-line tools serve nobody; safego is the recovery itself (its own test panics through it)
			if slash == "cmd" || slash == "integration" || slash == "internal/safego" || (path != "." && strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			key := slash + " " + fn.Name.Name
			check := func(e ast.Expr, pos token.Pos) {
				if lit, ok := e.(*ast.FuncLit); ok && defersRecover(lit.Body) {
					return
				}
				if _, listed := unrecovered[key]; listed {
					used[key] = true
					return
				}
				t.Errorf("%s: a goroutine of %s does not defer a recover (use safego.Go or defer safego.Recover)", fset.Position(pos), fn.Name.Name)
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.GoStmt:
					check(x.Call.Fun, x.Pos())
				case *ast.CallExpr:
					s, ok := x.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					pkg, _ := s.X.(*ast.Ident)
					switch {
					case s.Sel.Name == "DoChan" && len(x.Args) == 2:
						check(x.Args[1], x.Pos())
					case s.Sel.Name == "AfterFunc" && pkg != nil && (pkg.Name == "context" || pkg.Name == "time") && len(x.Args) == 2:
						check(x.Args[1], x.Pos())
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for key := range unrecovered {
		if !used[key] {
			t.Errorf("%q is listed as unrecovered but has no such goroutine any more: remove it", key)
		}
	}
}
