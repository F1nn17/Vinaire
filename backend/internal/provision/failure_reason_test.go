package provision

import (
	"errors"
	"testing"
)

// What OpenSSH without PAM makes x/crypto say for a wrong password (scripts/e2e-node-terminal.sh).
func TestARefusedKeyboardInteractiveCountsAsAFailedLogin(t *testing.T) {
	err := errors.New("SSH login to 10.0.0.1:22 failed: ssh: handshake failed: ssh: unexpected message type 51 (expected 60)")
	if got := FailureReason(err); got != "auth" {
		t.Fatalf("reason = %q, want auth", got)
	}
}
