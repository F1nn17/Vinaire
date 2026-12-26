package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Roadmap Phase 163: client-go's upgraded transports (SPDY, WebSocket) never call rest.Config.Dial, so each one built
// outside internal/kubeclient is a connection to a cluster without the dial guard.
func TestUpgradedConnectionsAreBuiltOnlyByKubeclient(t *testing.T) {
	forbidden := map[string][]string{
		"k8s.io/client-go/tools/remotecommand": {"NewSPDYExecutor", "NewSPDYExecutorRejectRedirects", "NewSPDYExecutorForTransports",
			"NewSPDYExecutorForProtocols", "NewWebSocketExecutor", "NewWebSocketExecutorForProtocols"},
		"k8s.io/client-go/transport/spdy":              {"RoundTripperFor"},
		"k8s.io/client-go/transport/websocket":         {"RoundTripperFor"},
		"k8s.io/client-go/tools/portforward":           {"NewSPDYOverWebsocketDialer"},
		"k8s.io/apimachinery/pkg/util/httpstream/spdy": {"NewRoundTripper", "NewRoundTripperWithProxy", "NewRoundTripperWithConfig"},
		"k8s.io/streaming/pkg/httpstream/spdy":         {"NewRoundTripper", "NewRoundTripperWithProxy", "NewRoundTripperWithConfig"},
	}
	for file, lines := range goSources(t) {
		if strings.HasPrefix(file, "internal/kubeclient/") {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, file, strings.Join(lines, "\n"), 0)
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]string{} // local name -> import path
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			if forbidden[path] == nil {
				continue
			}
			name := path[strings.LastIndex(path, "/")+1:]
			if imp.Name != nil {
				name = imp.Name.Name
			}
			if name == "." {
				t.Errorf("%s dot-imports %s, which hides what it builds from this rule", file, path)
			}
			names[name] = path
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && slices.Contains(forbidden[names[pkg.Name]], sel.Sel.Name) {
				t.Errorf("%s:%d builds %s.%s itself: use internal/kubeclient, which keeps the cluster's dial guard",
					file, fset.Position(sel.Pos()).Line, pkg.Name, sel.Sel.Name)
			}
			return true
		})
	}
}

// internal/kubeclient replaces any rest.Config.Dial with netguard's dialer on upgraded connections, which is right only
// while the dial guard is the one thing that sets it.
func TestOnlyTheDialGuardSetsRESTConfigDial(t *testing.T) {
	sets := regexp.MustCompile(`(\.|\b)Dial(\s*=[^=]|:\s)`)
	reviewed := map[string]string{
		"internal/clusters/kubeconfig.go": "cfg.Dial = netguard.DialContext(true)",
		// an SSH dialer of a provisioning request, not a rest.Config
		"internal/api/clusteradmin/ssh.go": "Dial: h.cfg.SSHDial",
	}
	for file, lines := range goSources(t) {
		for n, l := range lines {
			c := code(l)
			if !sets.MatchString(c) || (reviewed[file] != "" && strings.Contains(c, reviewed[file])) {
				continue
			}
			t.Errorf("%s:%d sets a Dial: SPDYRoundTripper (internal/kubeclient) would not honour it: %s", file, n+1, strings.TrimSpace(l))
		}
	}
}
