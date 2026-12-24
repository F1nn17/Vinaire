//go:build nodeterminal

// Package nodeterminal drives the node terminal end to end (Roadmap Phase 137): a real Vinaire pod in token sign-in mode, a real
// sshd in the network namespace of a k3d node, a real shell. scripts/e2e-node-terminal.sh builds the stand and sets NT_*.
package nodeterminal

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type stand struct {
	base, adminToken, readerToken, node, user, password, key, sshd string
}

func env(t *testing.T) stand {
	t.Helper()
	get := func(name string) string {
		v := os.Getenv(name)
		if v == "" {
			t.Fatalf("%s is not set - run scripts/e2e-node-terminal.sh", name)
		}
		return v
	}
	key, err := os.ReadFile(get("NT_KEY_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	return stand{
		base: get("NT_BASE_URL"), adminToken: get("NT_ADMIN_TOKEN"), readerToken: get("NT_READER_TOKEN"), node: get("NT_NODE"),
		user: get("NT_USER"), password: get("NT_PASSWORD"), key: string(key), sshd: get("NT_SSHD"),
	}
}

func (s stand) call(t *testing.T, cookie, method, path, body string) (int, []byte) {
	t.Helper()
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequest(method, s.base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != "" {
			req.Header.Set("Cookie", "vinaire_session="+cookie)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		// the terminal's own limiter: five attempts, then one every six seconds
		if res.StatusCode == http.StatusTooManyRequests && attempt < 5 {
			time.Sleep(7 * time.Second)
			continue
		}
		return res.StatusCode, raw
	}
}

func (s stand) login(t *testing.T, token string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"token": token})
	req, err := http.NewRequest(http.MethodPost, s.base+"/api/v1/auth/login", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	for _, c := range res.Cookies() {
		if c.Name == "vinaire_session" && c.Value != "" {
			return c.Value
		}
	}
	t.Fatalf("token sign-in failed: HTTP %d", res.StatusCode)
	return ""
}

func (s stand) fingerprint(t *testing.T, cookie string) string {
	t.Helper()
	code, raw := s.call(t, cookie, http.MethodPost, "/api/v1/nodes/terminal/hostkey", `{"host":"`+s.node+`","port":22}`)
	var out struct{ Fingerprint string }
	if code != http.StatusOK || json.Unmarshal(raw, &out) != nil || !strings.HasPrefix(out.Fingerprint, "SHA256:") {
		t.Fatalf("host key: HTTP %d %s", code, raw)
	}
	return out.Fingerprint
}

// terminal is one WebSocket with everything it has said so far.
type terminal struct {
	conn   *websocket.Conn
	output chan []byte
	seen   strings.Builder
}

func (s stand) dial(cookie string) (*websocket.Conn, *http.Response, error) {
	h := http.Header{}
	if cookie != "" {
		h.Set("Cookie", "vinaire_session="+cookie)
	}
	h.Set("Origin", s.base)
	return websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(s.base, "http")+"/api/v1/nodes/terminal/session", h)
}

func (s stand) open(t *testing.T, cookie string, auth map[string]string, fingerprint string) *terminal {
	t.Helper()
	var conn *websocket.Conn
	for attempt := 0; ; attempt++ {
		c, res, err := s.dial(cookie)
		if err == nil {
			conn = c
			break
		}
		if res != nil && res.StatusCode == http.StatusTooManyRequests && attempt < 5 {
			time.Sleep(7 * time.Second)
			continue
		}
		t.Fatalf("opening the terminal: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	first := map[string]any{"host": s.node, "port": 22, "username": s.user, "auth": auth, "hostKeyFingerprint": fingerprint, "cols": 120, "rows": 30}
	if err := conn.WriteJSON(first); err != nil {
		t.Fatal(err)
	}
	term := &terminal{conn: conn, output: make(chan []byte, 256)}
	go func() {
		defer close(term.output)
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			term.output <- data
		}
	}()
	return term
}

// expect reads until the output contains want.
func (tm *terminal) expect(t *testing.T, want string) {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for !strings.Contains(tm.seen.String(), want) {
		select {
		case data, ok := <-tm.output:
			if !ok {
				t.Fatalf("the socket closed before %q appeared; got %q", want, tm.seen.String())
			}
			tm.seen.Write(data)
		case <-deadline:
			t.Fatalf("no %q within 30 s; got %q", want, tm.seen.String())
		}
	}
}

// closed waits for the server to close the socket.
func (tm *terminal) closed(t *testing.T, within time.Duration) {
	t.Helper()
	deadline := time.After(within)
	for {
		select {
		case data, ok := <-tm.output:
			if !ok {
				return
			}
			tm.seen.Write(data)
		case <-deadline:
			t.Fatalf("the socket is still open after %v", within)
		}
	}
}

func (tm *terminal) run(t *testing.T) {
	t.Helper()
	// keys typed before the shell exists are dropped: wait for its prompt
	tm.expect(t, "$ ")
	// the marker is computed by the shell, so the echo of what was typed can't satisfy it
	if err := tm.conn.WriteJSON(map[string]string{"type": "stdin", "data": "echo nt-$((40+2))-$(id -un)\n"}); err != nil {
		t.Fatal(err)
	}
	tm.expect(t, "nt-42-"+os.Getenv("NT_USER"))
}

func (s stand) docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// shells counts the interactive SSH sessions the server holds.
func (s stand) shells(t *testing.T) int {
	return strings.Count(s.docker(t, "exec", s.sshd, "ps", "-o", "args"), ": "+s.user+"@pts")
}

func (s stand) waitNoShells(t *testing.T) {
	t.Helper()
	for i := 0; s.shells(t) != 0; i++ {
		if i > 30 {
			t.Fatalf("%d SSH session(s) still open on the node", s.shells(t))
		}
		time.Sleep(time.Second)
	}
}

// attempts counts the authentication attempts the server has logged.
func (s stand) attempts(t *testing.T) int {
	logs := s.docker(t, "logs", s.sshd)
	return strings.Count(logs, "Accepted ") + strings.Count(logs, "Failed ")
}

func TestNodeTerminal(t *testing.T) {
	s := env(t)
	admin := s.login(t, s.adminToken)
	password := map[string]string{"type": "password", "password": s.password}

	code, raw := s.call(t, admin, http.MethodGet, "/api/v1/nodes/terminal", "")
	if code != http.StatusOK || !bytes.Contains(raw, []byte(`"enabled":true`)) || !bytes.Contains(raw, []byte(s.node)) {
		t.Fatalf("status: HTTP %d %s", code, raw)
	}
	fp := s.fingerprint(t, admin)

	t.Run("password", func(t *testing.T) {
		term := s.open(t, admin, password, fp)
		term.run(t)
		if n := s.shells(t); n != 1 {
			t.Fatalf("expected one SSH session on the node, found %d", n)
		}
		_ = term.conn.Close()
		s.waitNoShells(t)
	})

	t.Run("key", func(t *testing.T) {
		term := s.open(t, admin, map[string]string{"type": "key", "privateKey": s.key}, fp)
		term.run(t)
		if !strings.Contains(s.docker(t, "logs", s.sshd), "Accepted publickey for "+s.user) {
			t.Fatal("the server did not log a public-key login")
		}
		_ = term.conn.Close()
		s.waitNoShells(t)
	})

	t.Run("wrong password", func(t *testing.T) {
		term := s.open(t, admin, map[string]string{"type": "password", "password": "not-the-password"}, fp)
		term.closed(t, 40*time.Second)
		t.Logf("the person is told: %q", term.seen.String())
		if !strings.Contains(term.seen.String(), "check the username") || s.shells(t) != 0 {
			t.Fatalf("expected a refused login, got %q", term.seen.String())
		}
	})

	t.Run("wrong host key", func(t *testing.T) {
		before := s.attempts(t)
		term := s.open(t, admin, password, "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
		term.closed(t, 40*time.Second)
		if !strings.Contains(term.seen.String(), "host key mismatch") {
			t.Fatalf("expected a host key mismatch, got %q", term.seen.String())
		}
		time.Sleep(2 * time.Second)
		if after := s.attempts(t); after != before {
			t.Fatalf("a credential was sent to a server with another host key (%d authentication attempts)", after-before)
		}
	})

	t.Run("not a node's address", func(t *testing.T) {
		code, raw := s.call(t, admin, http.MethodPost, "/api/v1/nodes/terminal/hostkey", `{"host":"10.255.255.254","port":22}`)
		if code != http.StatusBadRequest || !bytes.Contains(raw, []byte("not an address of a node")) {
			t.Fatalf("HTTP %d %s", code, raw)
		}
	})

	t.Run("without the right to create nodes", func(t *testing.T) {
		reader := s.login(t, s.readerToken)
		conn, res, err := s.dial(reader)
		if err == nil {
			_ = conn.Close()
			t.Fatal("the socket opened")
		}
		if res == nil || res.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403, got %v", res)
		}
	})

	t.Run("without a session", func(t *testing.T) {
		conn, res, err := s.dial("")
		if err == nil {
			_ = conn.Close()
			t.Fatal("the socket opened")
		}
		if res == nil || res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %v", res)
		}
	})

	t.Run("an administrator revokes the session", func(t *testing.T) {
		other := s.login(t, s.adminToken)
		refs := func() map[string]bool {
			code, raw := s.call(t, admin, http.MethodGet, "/api/v1/auth/sessions", "")
			var out struct {
				Sessions []struct{ Ref string } `json:"sessions"`
			}
			if code != http.StatusOK || json.Unmarshal(raw, &out) != nil {
				t.Fatalf("sessions: HTTP %d %s", code, raw)
			}
			m := map[string]bool{}
			for _, x := range out.Sessions {
				m[x.Ref] = true
			}
			return m
		}
		before := refs()
		victim := s.login(t, s.adminToken)
		var ref string
		for r := range refs() {
			if !before[r] {
				ref = r
			}
		}
		if ref == "" || other == "" {
			t.Fatal("could not find the new session in the list")
		}
		term := s.open(t, victim, password, fp)
		term.run(t)
		if code, raw := s.call(t, admin, http.MethodDelete, "/api/v1/auth/sessions/"+ref, ""); code/100 != 2 {
			t.Fatalf("revoke: HTTP %d %s", code, raw)
		}
		term.closed(t, 30*time.Second)
		if !strings.Contains(term.seen.String(), "session-ended") {
			t.Fatalf("the person is not told why: %q", term.seen.String())
		}
		s.waitNoShells(t)
	})

	t.Run("signing out", func(t *testing.T) {
		cookie := s.login(t, s.adminToken)
		term := s.open(t, cookie, password, fp)
		term.run(t)
		if code, raw := s.call(t, cookie, http.MethodPost, "/api/v1/auth/logout", ""); code/100 != 2 {
			t.Fatalf("logout: HTTP %d %s", code, raw)
		}
		term.closed(t, 30*time.Second)
		s.waitNoShells(t)
	})
}
