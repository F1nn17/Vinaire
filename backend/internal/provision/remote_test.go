package provision

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// replyServer is an SSH server that takes any password. An exec answers with what reply says; a shell greets.
// refuse names a request type it turns down.
func replyServer(t *testing.T, refuse string, reply func(cmd string) (stdout, stderr string, code byte)) (addr, fingerprint string) {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	hostKey, _ := ssh.NewSignerFromKey(priv)
	cfg := &ssh.ServerConfig{PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) { return nil, nil }}
	cfg.AddHostKey(hostKey)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	session := func(ch ssh.Channel, reqs <-chan *ssh.Request) {
		defer ch.Close()
		for req := range reqs {
			if req.Type == refuse {
				_ = req.Reply(false, nil)
				continue
			}
			_ = req.Reply(true, nil)
			var code byte
			switch req.Type {
			case "exec":
				n := binary.BigEndian.Uint32(req.Payload[:4])
				_, _ = io.ReadAll(ch)
				var out, errOut string
				out, errOut, code = reply(string(req.Payload[4 : 4+n]))
				_, _ = io.WriteString(ch, out)
				_, _ = io.WriteString(ch.Stderr(), errOut)
			case "shell":
				_, _ = io.WriteString(ch, "welcome\n")
			default:
				continue
			}
			_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, code})
			return
		}
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				conn, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				defer conn.Close()
				go ssh.DiscardRequests(reqs)
				for nc := range chans {
					if refuse == "session" {
						_ = nc.Reject(ssh.Prohibited, "no")
						continue
					}
					ch, creqs, err := nc.Accept()
					if err != nil {
						continue
					}
					go session(ch, creqs)
				}
			}()
		}
	}()
	return ln.Addr().String(), ssh.FingerprintSHA256(hostKey.PublicKey())
}

type syncBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.b = append(s.b, p...)
	return len(p), nil
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.b)
}

var rootLogin = Credentials{Username: "root", Password: "pw"}

func TestCaptureAndRunReportTheRemoteFailure(t *testing.T) {
	addr, fp := replyServer(t, "", func(cmd string) (string, string, byte) { return "  out  \n", "first\nno such file\n", 0 })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, err := Dial(ctx, addr, rootLogin, fp)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	reports := make(chan string, 1)
	safego.SetObserver(func(where string) { reports <- where })
	defer safego.SetObserver(nil)
	if out, err := r.Capture(ctx, "x"); err != nil || out != "out" {
		t.Errorf("%q, %v", out, err)
	}
	select {
	case <-reports:
		t.Error("a command that ran well was reported as a panic")
	case <-time.After(200 * time.Millisecond):
	}

	for name, c := range map[string]struct{ stderr, want string }{
		"with a reason":    {"first\nno such file", `command failed (exit status 3): "no such file"`},
		"without a reason": {"", "command failed (exit status 3)"},
	} {
		addr, fp := replyServer(t, "", func(string) (string, string, byte) { return "half", c.stderr, 3 })
		r, err := Dial(ctx, addr, rootLogin, fp)
		if err != nil {
			t.Fatal(err)
		}
		if out, err := r.Capture(ctx, "x"); err == nil || err.Error() != c.want || out != "" {
			t.Errorf("%s: %q, %v", name, out, err)
		}
		r.Close()
	}
}

func TestOpenShell(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	addr, fp := replyServer(t, "", nil)
	out := &syncBuffer{} // stdout and stderr are copied at the same time
	s, err := OpenShell(ctx, addr, rootLogin, fp, 80, 24, out)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Wait(); err != nil || out.String() != "welcome\n" {
		t.Errorf("%q, %v", out.String(), err)
	}

	for _, refuse := range []string{"session", "pty-req", "shell"} {
		addr, fp := replyServer(t, refuse, nil)
		if s, err := OpenShell(ctx, addr, rootLogin, fp, 80, 24, io.Discard); s != nil || err == nil || !strings.Contains(err.Error(), "opening a shell") {
			t.Errorf("%s refused: %v", refuse, err)
		}
	}

	// a refused host key is not explained as a wrong password
	if _, err := OpenShell(ctx, addr, rootLogin, "SHA256:wrong", 80, 24, io.Discard); !errors.Is(err, ErrHostKeyMismatch) || strings.Contains(err.Error(), "check the username") {
		t.Errorf("wrong host key: %v", err)
	}
	// nor is a server that was never reached
	ended, end := context.WithCancel(context.Background())
	end()
	if _, err := OpenShell(ended, addr, rootLogin, fp, 80, 24, io.Discard); !errors.Is(err, errUnreachable) || strings.Contains(err.Error(), "check the username") {
		t.Errorf("unreachable: %v", err)
	}
	keyOnly := newExecServer(t, "right", true)
	if _, err := OpenShell(ctx, keyOnly.addr, rootLogin, keyOnly.fingerprint, 80, 24, io.Discard); err == nil || !strings.Contains(err.Error(), "check the username") {
		t.Errorf("wrong password: %v", err)
	}
}

func TestAHostKeyIsNotInventedForASilentServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err == nil {
			_ = c.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if info, err := FetchHostKey(ctx, ln.Addr().String()); err == nil || info != (HostKeyInfo{}) || !strings.Contains(err.Error(), "handshake") {
		t.Errorf("%+v, %v", info, err)
	}
}

func TestPrivateKeyLogins(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	plain, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	locked, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte("open sesame"))
	if err != nil {
		t.Fatal(err)
	}
	key, lockedKey := Secret(pem.EncodeToMemory(plain)), Secret(pem.EncodeToMemory(locked))
	for name, c := range map[string]struct {
		creds Credentials
		want  string // "" = accepted
	}{
		"a key":            {Credentials{PrivateKey: key}, ""},
		"a locked key":     {Credentials{PrivateKey: lockedKey, Passphrase: "open sesame"}, ""},
		"no passphrase":    {Credentials{PrivateKey: lockedKey}, "passphrase-protected"},
		"wrong passphrase": {Credentials{PrivateKey: lockedKey, Passphrase: "no"}, "couldn't read the private key"},
		"not a key":        {Credentials{PrivateKey: "junk"}, "couldn't read the private key"},
		"nothing":          {Credentials{}, "a password or a private key is required"},
	} {
		methods, err := c.creds.authMethods()
		if c.want == "" && (err != nil || len(methods) != 1) {
			t.Errorf("%s: %d, %v", name, len(methods), err)
		}
		if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLinesAreCutWhereTheyEnd(t *testing.T) {
	var got []string
	w := &lineWriter{onLine: func(s string) { got = append(got, s) }}
	_, _ = w.Write([]byte("\nafter an empty line\r\n"))
	if !slices.Equal(got, []string{"after an empty line"}) {
		t.Fatalf("%q", got)
	}
	// a line with no end is held up to 8192 bytes, and passed on beyond that
	got = nil
	long := strings.Repeat("x", 8192)
	_, _ = w.Write([]byte(long))
	if len(got) != 0 {
		t.Fatalf("%d lines at the limit", len(got))
	}
	_, _ = w.Write([]byte("y"))
	if !slices.Equal(got, []string{long + "y"}) {
		t.Fatalf("%d lines past the limit", len(got))
	}
}

func TestWhatIsReadFromAControlPlane(t *testing.T) {
	ctx := context.Background()
	for name, p := range map[string]ClusterProvisioner{"k3s": K3s{}, "kubeadm": Kubeadm{}} {
		good := &fakeRunner{capture: "clusters:\n- x"}
		if got, err := p.FetchKubeconfig(ctx, good); err != nil || got.Reveal() != good.capture {
			t.Errorf("%s kubeconfig: %v", name, err)
		}
		if got, err := p.FetchKubeconfig(ctx, &fakeRunner{capture: "something"}); err == nil || got != "" {
			t.Errorf("%s: not a kubeconfig was taken", name)
		}
		if _, err := p.FetchKubeconfig(ctx, &fakeRunner{capture: "clusters:", err: io.EOF}); !errors.Is(err, io.EOF) {
			t.Errorf("%s: %v", name, err)
		}
		token := map[string]string{"k3s": k3sToken, "kubeadm": goodJoin}[name]
		if got, err := p.JoinTokenFromControlPlane(ctx, &fakeRunner{capture: token + "\n"}); err != nil || got.Reveal() != token {
			t.Errorf("%s token: %v", name, err)
		}
		if got, err := p.JoinTokenFromControlPlane(ctx, &fakeRunner{capture: "not a token"}); err == nil || got != "" {
			t.Errorf("%s: not a token was taken", name)
		}
		if _, err := p.JoinTokenFromControlPlane(ctx, &fakeRunner{capture: token, err: io.EOF}); !errors.Is(err, io.EOF) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTheK3sCertificateAddress(t *testing.T) {
	for address, ok := range map[string]bool{"node.example.com": true, "10.0.0.5": true, "2001:db8::1": true, "a; id": false, "": false} {
		f := &fakeRunner{}
		err := K3s{}.InstallControlPlane(context.Background(), f, ControlPlaneOptions{TLSSAN: address}, func(string) {})
		if (err == nil) != ok || (len(f.scripts) == 1) != ok {
			t.Errorf("%q: %v", address, err)
		}
	}
	f := &fakeRunner{}
	if err := (K3s{}).InstallControlPlane(context.Background(), f, ControlPlaneOptions{TLSSAN: "h", Version: "v1; id"}, func(string) {}); err == nil || len(f.scripts) != 0 {
		t.Errorf("a bad version ran: %v", err)
	}
}

func TestLoadingAKubeadmConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kubeadm.json")
	if _, err := LoadKubeadmConfig(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
	write := func(data []byte) {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(defaultKubeadmJSON)
	if c, err := LoadKubeadmConfig(path); err != nil || c.DefaultMinor() != DefaultKubeadmConfig().DefaultMinor() {
		t.Errorf("%v", err)
	}
	write([]byte("{"))
	if _, err := LoadKubeadmConfig(path); err == nil || !strings.Contains(err.Error(), "parse ") {
		t.Errorf("broken JSON: %v", err)
	}
	write([]byte("{}"))
	if _, err := LoadKubeadmConfig(path); err == nil || !strings.Contains(err.Error(), "at least one") {
		t.Errorf("an empty config: %v", err)
	}
}
