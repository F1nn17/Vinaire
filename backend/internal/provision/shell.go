package provision

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// Shell is an interactive login shell on a server, for the node terminal (owner's decision of 2026-12-23).
// It runs as the SSH account that logged in: no sudo is added.
type Shell struct {
	client  *ssh.Client
	session *ssh.Session
	stdin   io.WriteCloser
}

// OpenShell dials with the pinned host key (see Dial) and starts a shell on a PTY whose output goes to out.
// Stdout and stderr are written to out from two goroutines, so it must be safe for concurrent use.
func OpenShell(ctx context.Context, address string, creds Credentials, pinnedFingerprint string, cols, rows int, out io.Writer) (*Shell, error) {
	runner, err := Dial(ctx, address, creds, pinnedFingerprint)
	if err != nil {
		// the SSH library's own words for a refused login are hard to read
		if strings.Contains(err.Error(), "ssh: handshake failed") && !strings.Contains(err.Error(), "host key mismatch") {
			err = fmt.Errorf("%w (check the username and the password or key)", err)
		}
		return nil, err
	}
	r, ok := runner.(*sshRunner)
	if !ok {
		return nil, errors.New("no SSH connection")
	}
	s := &Shell{client: r.client}
	// opening the channel, the PTY and the shell all wait for the server: ctx bounds them too
	stop := context.AfterFunc(ctx, func() {
		defer safego.Recover(safego.NodeTerminal)
		_ = r.client.Close()
	})
	defer stop()
	if s.session, err = r.client.NewSession(); err == nil {
		s.session.Stdout, s.session.Stderr = out, out
		s.stdin, err = s.session.StdinPipe()
	}
	if err == nil {
		err = s.session.RequestPty("xterm-256color", rows, cols, ssh.TerminalModes{ssh.ECHO: 1})
	}
	if err == nil {
		err = s.session.Shell()
	}
	if err != nil {
		s.Close()
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("opening a shell: %w", err)
	}
	if !stop() {
		return nil, fmt.Errorf("opening a shell: %w", ctx.Err())
	}
	return s, nil
}

func (s *Shell) Write(p []byte) (int, error) { return s.stdin.Write(p) }

// Resize tells the server the terminal's new size.
func (s *Shell) Resize(cols, rows int) error { return s.session.WindowChange(rows, cols) }

// Wait returns when the shell ends.
func (s *Shell) Wait() error { return s.session.Wait() }

// Close ends the shell and the connection. It closes the transport straight away: saying goodbye on the channel
// first would block on a server that has stopped reading.
func (s *Shell) Close() { _ = s.client.Close() }

// NodeTerminalTarget is a validated login for the node terminal.
type NodeTerminalTarget struct {
	Host        string
	Port        int
	Address     string // host:port as it will be dialed
	Creds       Credentials
	AuthType    string
	Fingerprint string
	Cols, Rows  int
}
