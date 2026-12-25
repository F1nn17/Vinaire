package provision

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/f1nn17/vinaire/backend/internal/safego"
)

const dialTimeout = 15 * time.Second

// handshakeTimeout bounds the SSH handshake and login: ssh.NewClientConn takes no context and ignores
// ClientConfig.Timeout, so a server that accepts TCP and says nothing would otherwise hold the caller for ever.
const handshakeTimeout = 30 * time.Second

// ErrHostKeyMismatch: the server is not the one whose fingerprint the person confirmed.
var ErrHostKeyMismatch = errors.New("host key mismatch")

var errUnreachable = errors.New("couldn't connect")

// handshake is ssh.NewClientConn bounded by ctx and by handshakeTimeout. It closes conn when it fails.
func handshake(ctx context.Context, conn net.Conn, address string, cfg *ssh.ClientConfig) (ssh.Conn, <-chan ssh.NewChannel, <-chan *ssh.Request, error) {
	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
	stop := context.AfterFunc(ctx, func() {
		defer safego.Recover(safego.Provision)
		_ = conn.Close()
	})
	c, chans, reqs, err := ssh.NewClientConn(conn, address, cfg)
	if !stop() { // ctx ended and the connection is being closed under the handshake
		_ = conn.Close()
		return nil, nil, nil, ctx.Err()
	}
	if err != nil {
		_ = conn.Close()
		return nil, nil, nil, err
	}
	_ = conn.SetDeadline(time.Time{}) // the session itself has no deadline
	return c, chans, reqs, nil
}

// FailureReason puts a failed connection into one of a fixed set of words, for the audit trail: none of the
// server's own text belongs there.
func FailureReason(err error) string {
	var timeout net.Error
	switch {
	case errors.Is(err, ErrHostKeyMismatch):
		return "host-key"
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()):
		return "timeout"
	case errors.Is(err, errUnreachable):
		return "unreachable"
	// The second text: what x/crypto says when OpenSSH refuses a wrong password and then the keyboard-interactive
	// attempt outright (message 51, a refusal, where it waited for the server's questions). Found by the e2e stand.
	case errors.Is(err, errBadCredentials) || (err != nil && (strings.Contains(err.Error(), "ssh: unable to authenticate") ||
		strings.Contains(err.Error(), "ssh: unexpected message type 51 (expected 60)"))):
		return "auth"
	}
	return "other"
}

// Why a node terminal was refused, besides FailureReason's words for a failed connection. All of these are fixed words:
// they are metric labels (Roadmap Phase 141).
const (
	TerminalDisabled    = "disabled"     // the operator switched the terminal off
	TerminalTransport   = "transport"    // not over https
	TerminalCluster     = "cluster"      // no such cluster, or the session is not for it
	TerminalForbidden   = "forbidden"    // may not create nodes
	TerminalRate        = "rate"         // too many attempts
	TerminalLimitPerson = "limit-person" // this person already has as many open as one may
	TerminalLimitTotal  = "limit-total"  // every slot of the replica is taken
	TerminalHandshake   = "handshake"    // the WebSocket upgrade failed (the origin check included)
	TerminalRequest     = "request"      // the first message, the login or the target is not acceptable
	TerminalAbandoned   = "abandoned"    // the browser left while Vinaire was connecting
)

// TerminalRefusalReasons lists every value of the refusal metric's reason label.
var TerminalRefusalReasons = []string{
	TerminalDisabled, TerminalTransport, TerminalCluster, TerminalForbidden, TerminalRate, TerminalLimitPerson,
	TerminalLimitTotal, TerminalHandshake, TerminalRequest, TerminalAbandoned, "host-key", "timeout", "unreachable", "auth", "other",
}

var errBadCredentials = errors.New("unusable credentials")

// HostKeyInfo is what the user is asked to confirm before any credentials are
// sent: the server's SSH host key fingerprint (OpenSSH's SHA256:... format,
// the same string `ssh-keygen -lf` prints).
type HostKeyInfo struct {
	Fingerprint string `json:"fingerprint"`
	KeyType     string `json:"keyType"`
}

var errHostKeyCaptured = errors.New("host key captured")

// FetchHostKey connects, performs only the key exchange, records the server's
// host key and hangs up. No authentication is attempted, so no credentials
// are involved at this step.
func FetchHostKey(ctx context.Context, address string) (HostKeyInfo, error) {
	var info HostKeyInfo
	cfg := &ssh.ClientConfig{
		User: "vinaire-hostkey-probe",
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			info = HostKeyInfo{Fingerprint: ssh.FingerprintSHA256(key), KeyType: key.Type()}
			return errHostKeyCaptured
		},
		Timeout: dialTimeout,
	}
	conn, err := dialTCP(ctx, address)
	if err != nil {
		return HostKeyInfo{}, err
	}
	defer conn.Close()
	_, _, _, err = handshake(ctx, conn, address, cfg)
	if info.Fingerprint != "" {
		return info, nil
	}
	if err == nil {
		err = errors.New("no host key received")
	}
	return HostKeyInfo{}, fmt.Errorf("SSH handshake with %s failed: %w", address, err)
}

func dialTCP(ctx context.Context, address string) (net.Conn, error) {
	d := net.Dialer{Timeout: dialTimeout}
	conn, err := d.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("%w to %s: %w", errUnreachable, address, err)
	}
	return conn, nil
}

// Credentials are one SSH login. Exactly one of Password / PrivateKey is used
// (key wins if both are somehow set). They live only as long as the run.
type Credentials struct {
	Username   string
	Password   Secret
	PrivateKey Secret
	Passphrase Secret
}

func (c Credentials) authMethods() ([]ssh.AuthMethod, error) {
	if c.PrivateKey != "" {
		key := []byte(c.PrivateKey.Reveal())
		signer, err := ssh.ParsePrivateKey(key)
		var missing *ssh.PassphraseMissingError
		if errors.As(err, &missing) {
			if c.Passphrase == "" {
				return nil, errors.New("the private key is passphrase-protected — enter its passphrase")
			}
			signer, err = ssh.ParsePrivateKeyWithPassphrase(key, []byte(c.Passphrase.Reveal()))
		}
		if err != nil {
			return nil, errors.New("couldn't read the private key (wrong passphrase, or not a valid OpenSSH/PEM private key)")
		}
		return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil
	}
	if c.Password == "" {
		return nil, errors.New("a password or a private key is required")
	}
	pw := c.Password.Reveal()
	return []ssh.AuthMethod{
		ssh.Password(pw),
		// Some servers only offer keyboard-interactive for password logins.
		ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i := range answers {
				answers[i] = pw
			}
			return answers, nil
		}),
	}, nil
}

// Runner runs scripts on a remote machine as root.
type Runner interface {
	// Run executes script (sent over stdin, so nothing secret lands in a
	// process listing) and streams its combined output line by line.
	Run(ctx context.Context, script string, onLine func(string)) error
	// Capture executes script and returns its stdout without forwarding it
	// anywhere — for fetching a secret such as the join token.
	Capture(ctx context.Context, script string) (string, error)
	Close() error
}

type sshRunner struct {
	client *ssh.Client
	creds  Credentials

	probeOnce    sync.Once
	passwordless bool
}

// Dial opens an SSH connection that only proceeds if the server's host key
// fingerprint equals the one the user confirmed (ssh.HostKeyCallback, not
// InsecureIgnoreHostKey). A mismatch aborts during the handshake, before any
// credential is sent.
func Dial(ctx context.Context, address string, creds Credentials, pinnedFingerprint string) (Runner, error) {
	auth, err := creds.authMethods()
	if err != nil {
		return nil, fmt.Errorf("%w%.0w", err, errBadCredentials)
	}
	cfg := &ssh.ClientConfig{
		User: creds.Username,
		Auth: auth,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if got := ssh.FingerprintSHA256(key); got != pinnedFingerprint {
				return fmt.Errorf("%w: expected %s but the server presented %s — possible man-in-the-middle, aborted before sending credentials", ErrHostKeyMismatch, pinnedFingerprint, got)
			}
			return nil
		},
		Timeout: dialTimeout,
	}
	conn, err := dialTCP(ctx, address)
	if err != nil {
		return nil, err
	}
	c, chans, reqs, err := handshake(ctx, conn, address, cfg)
	if err != nil {
		return nil, fmt.Errorf("SSH login to %s failed: %w", address, err)
	}
	return &sshRunner{client: ssh.NewClient(c, chans, reqs), creds: creds}, nil
}

func (r *sshRunner) Close() error { return r.client.Close() }

// command picks how the script gets root. A non-root user goes through sudo. Whether sudo wants a password
// is asked first (sudoPasswordless): if it doesn't, the password is never sent — otherwise `sudo -S` would
// not read it and `sh -s` would take the password line for the first line of the script. When it does want
// one (and the login was by password) the password is fed to `sudo -S` on stdin, never as an argument; with a
// key login and a sudo that asks, `-n` fails with a clear message.
func (r *sshRunner) command(passwordless bool) (cmd, stdinPrefix string) {
	if r.creds.Username == "root" {
		return "sh -s", ""
	}
	if !passwordless && r.creds.PrivateKey == "" && r.creds.Password != "" {
		return "sudo -S -p '' sh -s", r.creds.Password.Reveal() + "\n"
	}
	return "sudo -n sh -s", ""
}

// sudoPasswordless runs `sudo -n true` once per connection: success means sudo needs no password.
func (r *sshRunner) sudoPasswordless() bool {
	r.probeOnce.Do(func() {
		sess, err := r.client.NewSession()
		if err != nil {
			return
		}
		defer sess.Close()
		r.passwordless = sess.Run("sudo -n true") == nil
	})
	return r.passwordless
}

// lineWriter turns a byte stream into lines.
type lineWriter struct {
	mu     sync.Mutex
	buf    []byte
	onLine func(string)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			if len(w.buf) > 8192 {
				w.emit(w.buf)
				w.buf = nil
			}
			break
		}
		w.emit(w.buf[:i])
		w.buf = w.buf[i+1:]
	}
	return len(p), nil
}

func (w *lineWriter) emit(b []byte) {
	if line := strings.TrimRight(string(b), "\r"); line != "" {
		w.onLine(line)
	}
}

func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.emit(w.buf)
		w.buf = nil
	}
}

func (r *sshRunner) exec(ctx context.Context, script string, stdout, stderr io.Writer) error {
	sess, err := r.client.NewSession()
	if err != nil {
		return fmt.Errorf("opening SSH session: %w", err)
	}
	defer sess.Close()

	passwordless := false
	if r.creds.Username != "root" {
		passwordless = r.sudoPasswordless()
	}
	cmd, prefix := r.command(passwordless)
	sess.Stdin = strings.NewReader(prefix + script)
	sess.Stdout = stdout
	sess.Stderr = stderr

	done := make(chan error, 1)
	go func() {
		defer func() {
			if v := recover(); v != nil {
				done <- safego.Report(safego.Provision, v)
			}
		}()
		done <- sess.Run(cmd)
	}()
	select {
	case err := <-done:
		var exit *ssh.ExitError
		if errors.As(err, &exit) {
			return fmt.Errorf("command failed (exit status %d)", exit.ExitStatus())
		}
		return err
	case <-ctx.Done():
		_ = sess.Close()
		return ctx.Err()
	}
}

func (r *sshRunner) Run(ctx context.Context, script string, onLine func(string)) error {
	w := &lineWriter{onLine: onLine}
	err := r.exec(ctx, script, w, w)
	w.flush()
	return err
}

func (r *sshRunner) Capture(ctx context.Context, script string) (string, error) {
	var out bytes.Buffer
	var errOut lineWriter
	var lastErr string
	errOut.onLine = func(l string) { lastErr = l }
	if err := r.exec(ctx, script, &out, &errOut); err != nil {
		errOut.flush()
		if lastErr != "" {
			return "", fmt.Errorf("%w: %s", err, strconv.Quote(lastErr))
		}
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}
