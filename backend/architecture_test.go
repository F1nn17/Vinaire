package main

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Who may import whom. Every dependency between the module's own packages is listed here; a new one is a decision made in
// review, not something that happens because an identifier was at hand. The layering, from the bottom:
//
//	leaf packages    (no internal import): the building blocks — audit, netguard, provision, rows, redisstore, ...
//	domain packages  build on leaf ones:   clusters, authn, gitops, helm, k8s, oidcbroker
//	api, stream      the two transports (REST and WebSocket). Neither imports the other; what they share lives below them,
//	                 and what stream needs from the REST layer it declares as an interface of its own (NodeTerminalGate)
//	main             wires it all
//
// Only non-test files are read: a test may reach further.
var allowedImports = map[string][]string{
	".": {"api", "api/nodes", "audit", "authn", "backup", "clusters", "config", "gitops", "helm", "k8s", "keyprovider", "leader", "metrics", "netguard",
		"originrule", "provision", "redisstore", "safego", "securitychecks", "stream", "tracing", "trustedproxy", "forwardhost"},
	"cmd/vinaire-audit-verify": {"audit"},
	"cmd/vinaire-loadtest":     {},

	"api": {"api/backups", "api/catalog", "api/clusteradmin", "api/nodes", "api/respond", "api/signin", "apps", "audit", "authn", "backup", "clusters", "diagnose", "forwardhost", "gitops", "helm", "k8s",
		"logging", "metricsstack", "originrule", "provision", "rows", "safego", "scaledown", "securitychecks", "trustedproxy"},
	// an area of the REST layer (docs/adr/split-api-by-area.md): it never imports api, and learns of the caller only through
	// the Host it is given. An area is allowed authn or clusters only where what it manages is Vinaire's own configuration
	// (signin, clusteradmin)
	"api/backups":      {"api/respond", "backup", "k8s"},
	"api/catalog":      {"api/respond", "helm", "imagetags", "instances", "k8s"},
	"api/nodes":        {"api/machine", "api/respond", "k8s", "provision", "rows"},
	"api/respond":      {},
	"api/machine":      {"api/respond", "provision"},
	"api/clusteradmin": {"api/machine", "api/respond", "clusters", "provision", "safego"},
	"api/signin":       {"api/respond", "authn", "clusters", "keycloak", "netguard", "oidcbroker", "trustedproxy"},
	"stream":           {"audit", "authn", "clusters", "k8s", "kubeclient", "originrule", "provision", "rows", "safego"},

	"authn":      {"safego", "trustedproxy"},
	"clusters":   {"keyprovider", "kubeclient", "netguard", "safego"},
	"gitops":     {"clusters", "safego", "scaledown"},
	"helm":       {"netguard", "safego", "scaledown"},
	"imagetags":  {"netguard"},
	"k8s":        {"backup", "kubeclient", "safego"},
	"oidcbroker": {"authn"},

	"apps": {}, "audit": {}, "backup": {}, "config": {}, "diagnose": {}, "forwardhost": {}, "instances": {}, "keycloak": {}, "keyprovider": {},
	"kubeclient": {"netguard"}, "leader": {}, "logging": {}, "metrics": {}, "metricsstack": {}, "netguard": {}, "provision": {"safego"},
	"originrule": {"trustedproxy"}, "redisstore": {}, "rows": {}, "safego": {}, "scaledown": {}, "securitychecks": {}, "tracing": {}, "trustedproxy": {},
}

func TestPackagesImportOnlyWhatTheyMay(t *testing.T) {
	const module = "github.com/f1nn17/vinaire/backend"
	got := map[string]map[string]bool{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		pkg := strings.TrimPrefix(filepath.ToSlash(filepath.Dir(path)), "internal/")
		if got[pkg] == nil {
			got[pkg] = map[string]bool{}
		}
		for _, imp := range f.Imports {
			name, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return err
			}
			if rest, ok := strings.CutPrefix(name, module+"/"); ok {
				got[pkg][strings.TrimPrefix(rest, "internal/")] = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	var names []string
	for pkg := range got {
		names = append(names, pkg)
	}
	sort.Strings(names)
	for _, pkg := range names {
		allowed, listed := allowedImports[pkg]
		if !listed {
			t.Errorf("package %q is not in allowedImports: add it with what it may import", pkg)
			continue
		}
		for imp := range got[pkg] {
			if !slices.Contains(allowed, imp) {
				t.Errorf("%q imports %q, which allowedImports does not allow", pkg, imp)
			}
		}
		// a permission nobody uses would let the dependency come back unnoticed
		for _, a := range allowed {
			if !got[pkg][a] {
				t.Errorf("allowedImports lets %q import %q, but it doesn't: remove it from the list", pkg, a)
			}
		}
	}
	for pkg := range allowedImports {
		if got[pkg] == nil {
			t.Errorf("allowedImports names %q, which is not a package here", pkg)
		}
	}
}
