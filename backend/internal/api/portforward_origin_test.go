package api

// Roadmap Phase 166: a protocol upgrade through the port-forward proxy (a WebSocket is a GET) is judged by the same
// Origin rule as a write. SameSite does not keep out a page on a sibling subdomain: it is the same site, the session
// cookie goes with its handshake.

import (
	"bufio"
	"net/http"
	"testing"

	"github.com/f1nn17/vinaire/backend/internal/k8s"
	"github.com/f1nn17/vinaire/backend/internal/originrule"
)

// upgrade sends a handshake with these headers and returns the status of the answer.
func (rig *proxyRig) upgrade(t *testing.T, headers string) int {
	t.Helper()
	c, br := rig.open(t, "GET", "/ws", headers, "")
	res, err := http.ReadResponse(br, &http.Request{Method: "GET"})
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode == http.StatusSwitchingProtocols {
		echo(t, c, bufio.NewReader(br))
	}
	_ = c.Close()
	rig.returned(t)
	return res.StatusCode
}

func TestAPortForwardUpgradeChecksTheOrigin(t *testing.T) {
	const sibling = "Origin: https://evil.example.com\r\n"
	for name, c := range map[string]struct {
		opts    []OriginOption
		headers func(host string) string
		want    int
	}{
		"a sibling subdomain": {headers: func(string) string { return wsHeaders + sibling + "Sec-Fetch-Site: same-site\r\n" }, want: 403},
		"another site":        {headers: func(string) string { return wsHeaders + "Origin: https://attacker.test\r\n" }, want: 403},
		"lower case": {headers: func(string) string {
			return "connection: upgrade\r\nupgrade: WebSocket\r\norigin: https://evil.example.com\r\n"
		}, want: 403},
		"several Connection tokens": {headers: func(string) string {
			return "Connection: keep-alive, UPGRADE\r\nUpgrade: websocket\r\n" + sibling
		}, want: 403},
		"two Connection lines": {headers: func(string) string {
			return "Connection: keep-alive\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n" + sibling
		}, want: 403},
		"not a WebSocket": {headers: func(string) string {
			return "Connection: Upgrade\r\nUpgrade: something-else\r\n" + sibling
		}, want: 403},
		"the same origin":    {headers: func(h string) string { return wsHeaders + "Origin: http://" + h + "\r\n" }, want: 101},
		"no Origin (a tool)": {headers: func(string) string { return wsHeaders }, want: 101},
		"the sandboxed page": {headers: func(string) string { return wsHeaders + "Origin: null\r\n" }, want: 101},
		"the sandboxed page, with fetch metadata": {
			headers: func(string) string { return wsHeaders + "Origin: null\r\nSec-Fetch-Site: cross-site\r\n" }, want: 101,
		},
		"a sibling's sandboxed frame": {
			headers: func(string) string { return wsHeaders + "Origin: null\r\nSec-Fetch-Site: same-site\r\n" }, want: 403,
		},
		"null with a cross-site cookie": {
			opts:    []OriginOption{WithoutNullProxyOrigin()},
			headers: func(string) string { return wsHeaders + "Origin: null\r\n" }, want: 403,
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newProxyRig(t, OriginGuard(originrule.Rule{}, c.opts...))
			if got := rig.upgrade(t, c.headers(rig.addr)); got != c.want {
				t.Fatalf("status %d, want %d", got, c.want)
			}
			if c.want == http.StatusForbidden {
				if n := k8s.ActivePortForwardConns.Load(); n != 0 {
					t.Errorf("%d connections into the pod", n)
				}
				for _, e := range rig.hs.records(t) {
					if e.Action == "portforward" {
						t.Errorf("the pod was reached: %+v", e)
					}
				}
			}
		})
	}
}

// Ordinary navigation is not an upgrade, whatever it says about where it came from.
func TestAPortForwardNavigationIsNotOriginChecked(t *testing.T) {
	for name, headers := range map[string]string{
		"a link on another site":      "Sec-Fetch-Site: cross-site\r\n",
		"a sibling's fetch":           "Origin: https://evil.example.com\r\nSec-Fetch-Site: same-site\r\n",
		"a front proxy's Connection":  "Connection: upgrade\r\nSec-Fetch-Site: cross-site\r\n",
		"an Upgrade the proxy strips": "Upgrade: \r\nConnection: Upgrade\r\nSec-Fetch-Site: cross-site\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			rig := newProxyRig(t, OriginGuard(originrule.Rule{}))
			c, br := rig.open(t, "GET", "/sse", headers, "")
			res, err := http.ReadResponse(br, &http.Request{Method: "GET"})
			if err != nil || res.StatusCode != http.StatusOK {
				t.Fatalf("%v %+v", err, res)
			}
			_ = c.Close()
			rig.returned(t)
		})
	}
}
