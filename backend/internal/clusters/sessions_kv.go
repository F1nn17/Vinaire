package clusters

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

// sessionsSecretName is the Secret the shared session store lives in (Roadmap Phase
// 48): Vinaire's own namespace, written with its own identity, like the registry.
const sessionsSecretName = "vinaire-sessions"

// SessionBackend is the Secret-backed place for shared sessions. One key per
// session, changed with a merge patch of that key alone, so replicas never overwrite
// each other. Values arrive already sealed.
type SessionBackend struct {
	s *SecretStore
	// turn lets one version-checked session write of this replica run at a time (Roadmap Phase 140): every login writes
	// the same Secret, so a replica's own simultaneous logins refused each other until their retries ran out.
	turnOnce sync.Once
	turn     chan struct{}
}

// guardedAttempts is how often a session write is tried again when another replica changed the Secret in between;
// the pauses grow to guardedMaxPause and are random, so replicas don't collide in step. The caller's context bounds all.
const (
	guardedAttempts = 30
	guardedMaxPause = 200 * time.Millisecond
)

// takeTurn waits for this replica's turn to write; the returned function gives it up.
func (b *SessionBackend) takeTurn(ctx context.Context) (func(), error) {
	b.turnOnce.Do(func() { b.turn = make(chan struct{}, 1) })
	select {
	case b.turn <- struct{}{}:
		return func() { <-b.turn }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// pause waits a random moment before attempt i (none before the first).
func pause(ctx context.Context, i int) error {
	if i == 0 {
		return ctx.Err()
	}
	limit := min(guardedMaxPause, 5*time.Millisecond<<min(i, 10))
	select {
	case <-time.After(rand.N(limit)): // #nosec G404 -- spreads retries apart, not a secret
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// NewSessionBackend is the shared-session backend over any clientset and namespace. The server builds its backend through
// SecretStore.SessionBackend (which requires the store's key); this is for the integration tests, which put two stores
// on one real Secret (Roadmap Phase 110).
func NewSessionBackend(cs kubernetes.Interface, namespace string) *SessionBackend {
	return &SessionBackend{s: &SecretStore{clientset: cs, namespace: namespace}}
}

// SessionBackend returns the shared-session backend, and the cipher that seals it.
// ok is false when the store has no encryption key: a session holds a Kubernetes
// token, and it is never written unsealed.
func (s *SecretStore) SessionBackend() (b *SessionBackend, sealer *Cipher, ok bool) {
	if s.cipher == nil {
		return nil, nil, false
	}
	return &SessionBackend{s: s}, s.cipher, true
}

func (b *SessionBackend) Snapshot(ctx context.Context) (map[string][]byte, error) {
	sec, err := b.s.clientset.CoreV1().Secrets(b.s.namespace).Get(ctx, sessionsSecretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return map[string][]byte{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get %s secret: %w", sessionsSecretName, err)
	}
	return sec.Data, nil
}

func (b *SessionBackend) patch(ctx context.Context, key string, value any) error {
	body, err := json.Marshal(map[string]any{"data": map[string]any{key: value}})
	if err != nil {
		return err
	}
	_, err = b.s.clientset.CoreV1().Secrets(b.s.namespace).Patch(ctx, sessionsSecretName, types.MergePatchType, body, metav1.PatchOptions{})
	return err
}

// Put stores one sealed session (creating the Secret on first use).
func (b *SessionBackend) Put(ctx context.Context, key string, sealed []byte) error {
	err := b.patch(ctx, key, sealed) // []byte marshals as base64, which is what Secret data wants
	if apierrors.IsNotFound(err) {
		_, cerr := b.s.clientset.CoreV1().Secrets(b.s.namespace).Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: sessionsSecretName, Namespace: b.s.namespace},
			Data:       map[string][]byte{key: sealed},
		}, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(cerr) { // another replica created it first
			return b.patch(ctx, key, sealed)
		}
		return cerr
	}
	return err
}

// PutGuarded stores one sealed session decided on the Secret as it is NOW: it reads the Secret, hands its current data
// to build, which says whether the session may be added and returns the sealed value (or an error, which is returned
// as it is and writes nothing), and writes the key with the resourceVersion that was read — so two replicas that both
// saw room for one more can't both take it: the second patch is a Conflict, re-read, and build then sees the first
// one's session. Roadmap Phase 114 (VAI-03).
func (b *SessionBackend) PutGuarded(ctx context.Context, key string, build func(current map[string][]byte) ([]byte, error)) error {
	done, err := b.takeTurn(ctx)
	if err != nil {
		return err
	}
	defer done()
	for i := 0; i < guardedAttempts; i++ {
		if err := pause(ctx, i); err != nil {
			return err
		}
		sec, err := b.s.clientset.CoreV1().Secrets(b.s.namespace).Get(ctx, sessionsSecretName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			sealed, berr := build(map[string][]byte{})
			if berr != nil {
				return berr
			}
			_, cerr := b.s.clientset.CoreV1().Secrets(b.s.namespace).Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: sessionsSecretName, Namespace: b.s.namespace},
				Data:       map[string][]byte{key: sealed},
			}, metav1.CreateOptions{})
			if apierrors.IsAlreadyExists(cerr) { // another replica created it first: decide again against its content
				continue
			}
			return cerr
		}
		if err != nil {
			return fmt.Errorf("get %s secret: %w", sessionsSecretName, err)
		}
		sealed, berr := build(sec.Data)
		if berr != nil {
			return berr
		}
		err = b.patchAt(ctx, sec.ResourceVersion, key, sealed)
		if err == nil {
			return nil
		}
		if !apierrors.IsConflict(err) {
			return err
		}
	}
	return fmt.Errorf("the %s secret kept changing; couldn't save the session", sessionsSecretName)
}

// PutIfPresent replaces one session only if its key is still in the Secret: the patch carries the resourceVersion it was
// read at, so a key removed in between (a revoke on another replica) makes it a Conflict, which is read again — and the
// key is then missing. Roadmap Phase 100.
func (b *SessionBackend) PutIfPresent(ctx context.Context, key string, sealed []byte) (bool, error) {
	return b.ReplaceGuarded(ctx, key, func(map[string][]byte) ([]byte, error) { return sealed, nil })
}

// ReplaceGuarded is PutIfPresent with the decision made on the Secret as it is NOW, like PutGuarded: it replaces one
// session only if its key is still there, and only if build — handed the current data — returns the new sealed value
// instead of an error (which is returned as it is and writes nothing). The patch carries the resourceVersion read, so a
// key removed meanwhile is never brought back and two replicas can't both fit a value the Secret has no room for. Roadmap
// Phase 116 (VAI-06).
func (b *SessionBackend) ReplaceGuarded(ctx context.Context, key string, build func(current map[string][]byte) ([]byte, error)) (bool, error) {
	done, err := b.takeTurn(ctx)
	if err != nil {
		return false, err
	}
	defer done()
	for i := 0; i < guardedAttempts; i++ {
		if err := pause(ctx, i); err != nil {
			return false, err
		}
		sec, err := b.s.clientset.CoreV1().Secrets(b.s.namespace).Get(ctx, sessionsSecretName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("get %s secret: %w", sessionsSecretName, err)
		}
		if _, ok := sec.Data[key]; !ok {
			return false, nil
		}
		sealed, berr := build(sec.Data)
		if berr != nil {
			return false, berr
		}
		err = b.patchAt(ctx, sec.ResourceVersion, key, sealed)
		if err == nil {
			return true, nil
		}
		if !apierrors.IsConflict(err) {
			return false, err
		}
	}
	return false, fmt.Errorf("the %s secret kept changing; couldn't save the session", sessionsSecretName)
}

// Remove deletes one session; a Secret that isn't there is not an error.
func (b *SessionBackend) Remove(ctx context.Context, key string) error {
	err := b.patch(ctx, key, nil)
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// RemoveAll is Remove of several keys with one patch (authn.BulkKV).
func (b *SessionBackend) RemoveAll(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	data := make(map[string]any, len(keys))
	for _, k := range keys {
		data[k] = nil
	}
	body, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		return err
	}
	_, err = b.s.clientset.CoreV1().Secrets(b.s.namespace).Patch(ctx, sessionsSecretName, types.MergePatchType, body, metav1.PatchOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// A lease is a plain key "holder|unix-expiry" (nothing secret in it), taken with a merge patch that carries the Secret's
// resourceVersion: the API server refuses it if anything in the Secret changed since it was read, so two replicas can
// never both take the same free lease. A refused patch is re-read and tried again.
const claimAttempts = 6

func parseLease(v []byte) (holder string, until time.Time) {
	h, e, ok := strings.Cut(string(v), "|")
	if !ok {
		return "", time.Time{}
	}
	n, err := strconv.ParseInt(e, 10, 64)
	if err != nil {
		return "", time.Time{}
	}
	return h, time.Unix(n, 0)
}

func (b *SessionBackend) Claim(ctx context.Context, key, holder string, ttl time.Duration) (bool, error) {
	for i := 0; i < claimAttempts; i++ {
		sec, err := b.s.clientset.CoreV1().Secrets(b.s.namespace).Get(ctx, sessionsSecretName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			// no Secret yet: nobody has a session, but make it so the claim has somewhere to live
			if perr := b.Put(ctx, key, []byte(fmt.Sprintf("%s|%d", holder, time.Now().Add(ttl).Unix()))); perr != nil {
				return false, perr
			}
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("get %s secret: %w", sessionsSecretName, err)
		}
		if h, until := parseLease(sec.Data[key]); h != "" && h != holder && until.After(time.Now()) {
			return false, nil
		}
		value := []byte(fmt.Sprintf("%s|%d", holder, time.Now().Add(ttl).Unix()))
		if err := b.patchAt(ctx, sec.ResourceVersion, key, value); err == nil {
			return true, nil
		} else if !apierrors.IsConflict(err) {
			return false, err
		}
	}
	return false, nil // never got a quiet moment: someone else is busy with this Secret — not ours to take
}

func (b *SessionBackend) Release(ctx context.Context, key, holder string) error {
	for i := 0; i < claimAttempts; i++ {
		sec, err := b.s.clientset.CoreV1().Secrets(b.s.namespace).Get(ctx, sessionsSecretName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if h, _ := parseLease(sec.Data[key]); h != holder {
			return nil // not ours any more (it expired and someone else took it): leave it
		}
		if err := b.patchAt(ctx, sec.ResourceVersion, key, nil); err == nil || apierrors.IsNotFound(err) {
			return nil
		} else if !apierrors.IsConflict(err) {
			return err
		}
	}
	return nil // it lapses by itself
}

// patchAt is patch that fails with a Conflict unless the Secret is still at resourceVersion rv.
func (b *SessionBackend) patchAt(ctx context.Context, rv, key string, value any) error {
	body, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"resourceVersion": rv},
		"data":     map[string]any{key: value},
	})
	if err != nil {
		return err
	}
	_, err = b.s.clientset.CoreV1().Secrets(b.s.namespace).Patch(ctx, sessionsSecretName, types.MergePatchType, body, metav1.PatchOptions{})
	return err
}
