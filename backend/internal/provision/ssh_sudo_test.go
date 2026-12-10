package provision

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// execServer is an SSH server that accepts exec requests and records what was run and what arrived on stdin.
type execServer struct {
	addr, fingerprint string
	passwordlessSudo  bool
	mu                sync.Mutex
	commands          []string
	stdin             []string
}

func newExecServer(t *testing.T, password string, passwordlessSudo bool) *execServer {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	hostKey, _ := ssh.NewSignerFromKey(priv)
	es := &execServer{fingerprint: ssh.FingerprintSHA256(hostKey.PublicKey()), passwordlessSudo: passwordlessSudo}
	cfg := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
		if string(pw) == password {
			return nil, nil
		}
		return nil, io.ErrUnexpectedEOF
	}}
	cfg.AddHostKey(hostKey)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	es.addr = ln.Addr().String()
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
				go ssh.DiscardRequests(reqs)
				for nc := range chans {
					ch, creqs, err := nc.Accept()
					if err != nil {
						continue
					}
					go es.session(ch, creqs)
				}
				_ = conn.Close()
			}()
		}
	}()
	return es
}

func (es *execServer) session(ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer ch.Close()
	for req := range reqs {
		if req.Type != "exec" {
			_ = req.Reply(false, nil)
			continue
		}
		n := binary.BigEndian.Uint32(req.Payload[:4])
		cmd := string(req.Payload[4 : 4+n])
		_ = req.Reply(true, nil)
		es.mu.Lock()
		es.commands = append(es.commands, cmd)
		es.mu.Unlock()
		code := uint32(0)
		if cmd == "sudo -n true" {
			if !es.passwordlessSudo {
				code = 1
			}
		} else {
			// like sh -s: read the whole script from stdin
			b, _ := io.ReadAll(ch)
			es.mu.Lock()
			es.stdin = append(es.stdin, string(b))
			es.mu.Unlock()
		}
		_, _ = ch.SendRequest("exit-status", false, []byte{byte(code >> 24), byte(code >> 16), byte(code >> 8), byte(code)})
		return
	}
}

func runAsSudoer(t *testing.T, es *execServer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, err := Dial(ctx, es.addr, Credentials{Username: "deploy", Password: "hunter2-pw"}, es.fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.Run(ctx, "echo hello\n", func(string) {}); err != nil {
		t.Fatalf("run: %v", err)
	}
}

func TestPasswordIsNotSentWhenSudoNeedsNone(t *testing.T) {
	es := newExecServer(t, "hunter2-pw", true)
	runAsSudoer(t, es)
	es.mu.Lock()
	defer es.mu.Unlock()
	if len(es.commands) != 2 || es.commands[0] != "sudo -n true" || es.commands[1] != "sudo -n sh -s" {
		t.Fatalf("commands = %q", es.commands)
	}
	for _, in := range es.stdin {
		if strings.Contains(in, "hunter2-pw") {
			t.Fatalf("the password reached the shell's stdin: %q", in)
		}
	}
	for _, c := range es.commands {
		if strings.Contains(c, "hunter2-pw") {
			t.Fatal("the password is in a command line")
		}
	}
}

func TestPasswordGoesToSudoOnStdinWhenSudoAsks(t *testing.T) {
	es := newExecServer(t, "hunter2-pw", false)
	runAsSudoer(t, es)
	es.mu.Lock()
	defer es.mu.Unlock()
	if len(es.commands) != 2 || es.commands[1] != "sudo -S -p '' sh -s" {
		t.Fatalf("commands = %q", es.commands)
	}
	if len(es.stdin) != 1 || !strings.HasPrefix(es.stdin[0], "hunter2-pw\n") {
		t.Fatalf("stdin = %q", es.stdin)
	}
	for _, c := range es.commands {
		if strings.Contains(c, "hunter2-pw") {
			t.Fatal("the password is in a command line")
		}
	}
}
