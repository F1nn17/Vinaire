package authn

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Roadmap Phase 174 (audit VNR-28): codes and grants of the port-forward hosts end with their session.

// endings are the ways a session ends; each gets the store that is asked and the session.
var endings = map[string]struct {
	sharedOnly bool
	end        func(t *testing.T, s ForwardStore, sess *Session)
}{
	"Delete": {false, func(_ *testing.T, s ForwardStore, sess *Session) { s.(Store).Delete(sess.ID) }},
	"DeleteStrict": {true, func(t *testing.T, s ForwardStore, sess *Session) {
		if err := s.(StrictDeleter).DeleteStrict(sess.ID); err != nil {
			t.Fatal(err)
		}
	}},
	"Revoke": {false, func(t *testing.T, s ForwardStore, sess *Session) {
		if ok, err := s.(Lister).Revoke(Ref(sess.ID)); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}},
	"RevokeMatching": {false, func(t *testing.T, s ForwardStore, _ *Session) {
		n, err := s.(interface {
			RevokeMatching(LogoutMatch) (int, error)
		}).RevokeMatching(LogoutMatch{Issuer: "https://idp", Sid: "ended"})
		if n != 1 || err != nil {
			t.Fatal(n, err)
		}
	}},
	"Evict": {true, func(t *testing.T, s ForwardStore, sess *Session) {
		s.(*SharedStore).refresh(0)
		if err := s.(evictor).Evict(Ref(sess.ID)); err != nil {
			t.Fatal(err)
		}
	}},
}

func TestCodesAndGrantsEndWithTheirSession(t *testing.T) {
	for how, e := range endings {
		for name, s := range forwardStores(t) {
			if e.sharedOnly && name == "memory" {
				continue
			}
			t.Run(how+"/"+name, func(t *testing.T) {
				a, b := s[0], s[1]
				ended := &Session{ID: "ended-" + NewSessionID(), K8sToken: "t", Issuer: "https://idp", Subject: "ann", Sid: "ended", ExpiresAt: time.Now().Add(time.Hour)}
				other := &Session{ID: "other-" + NewSessionID(), K8sToken: "u", Issuer: "https://idp", Subject: "bob", Sid: "other", ExpiresAt: time.Now().Add(time.Hour)}
				for _, sess := range []*Session{ended, other} {
					if err := a.(Store).Create(sess); err != nil {
						t.Fatal(err)
					}
				}
				// as in the handler, the hosts' key is there before the first code
				if _, err := a.ForwardKey(); err != nil {
					t.Fatal(err)
				}
				if _, err := b.ForwardKey(); err != nil {
					t.Fatal(err)
				}
				a.Grant("a-has-looked-at-the-store")
				// made on the other replica a moment ago: the one that ends the session has not seen them
				for _, err := range []error{
					b.PutCode("code", aForward(ended.ID, "l1", time.Minute)),
					b.PutCode("redeemed", aForward(ended.ID, "l2", time.Minute)),
					b.PutGrant("grant", aForward(ended.ID, "l3", time.Hour)),
					b.PutGrant("others", aForward(other.ID, "l4", time.Hour)),
				} {
					if err != nil {
						t.Fatal(err)
					}
				}
				if _, ok := b.TakeCode("redeemed"); !ok {
					t.Fatal("not redeemed")
				}
				e.end(t, a, ended)
				if left := entriesOf(t, a, ended.ID); len(left) != 0 {
					t.Errorf("left of the ended session: %v", left)
				}
				if n := len(entriesOf(t, a, other.ID)); n != 1 {
					t.Errorf("another session has %d entries, want 1", n)
				}
			})
		}
	}
}

// entriesOf names what the store itself (not a replica's view) keeps for a session; a redeemed code counts too, so for
// the shared store every "f-" key that is not another session's is one.
func entriesOf(t *testing.T, s ForwardStore, session string) []string {
	t.Helper()
	var out []string
	switch st := s.(type) {
	case *MemoryStore:
		st.mu.Lock()
		defer st.mu.Unlock()
		for k, f := range st.forwards {
			if f.Session == session {
				out = append(out, k)
			}
		}
	case *SharedStore:
		raw, err := st.kv.Snapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range raw {
			if !strings.HasPrefix(k, forwardPrefix) {
				continue
			}
			f, ok := st.decodeForward(v, time.Now())
			// a redeemed code that names no session is nobody's: it must be gone with the ended one
			if ok && (f.Session == session || (f.Session == "" && strings.HasPrefix(session, "ended-"))) {
				out = append(out, k)
			}
		}
	}
	return out
}

func TestEntriesOfEndedSessionsDoNotBlockAnotherPerson(t *testing.T) {
	t.Run("memory", func(t *testing.T) {
		s := NewMemoryStore()
		s.forwards = map[string]Forward{}
		for i := range maxMemoryForwards {
			token := fmt.Sprint(i)
			s.forwards[grantID(token)] = aForward("gone-"+token, "l", time.Hour)
		}
		if err := s.Create(&Session{ID: "live", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		if err := s.PutCode("code", aForward("live", "l", time.Minute)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("shared", func(t *testing.T) {
		kv := newFakeKV()
		s := NewSharedStore(kv, fakeSealer{})
		for i := range 2 * maxSharedSessions {
			token := fmt.Sprint(i)
			sealed, err := s.sealForward(aForward("gone-"+token, "l", time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			kv.data[grantID(token)] = sealed
		}
		live := &Session{ID: "live", K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)}
		if err := s.Create(live); err != nil {
			t.Fatal(err)
		}
		if err := s.PutCode("code", aForward("live", "l", time.Minute)); err != nil {
			t.Fatal(err)
		}
		if _, ok := s.Code("code"); !ok {
			t.Error("the code is not there")
		}
	})
}

// One person holds at most forwardsPerPerson codes, and as many grants, however many sessions they sign in with.
func TestOnePersonsGrantsAreBoundedAcrossSessions(t *testing.T) {
	for name, s := range forwardStores(t) {
		t.Run(name, func(t *testing.T) {
			a := s[0]
			put := func(i int, owner string) {
				t.Helper()
				f := aForward(fmt.Sprintf("%s-%d", owner, i/4), fmt.Sprintf("l%d", i), time.Hour)
				f.Owner = owner
				f.Issued = time.Now().Add(time.Duration(i) * time.Millisecond)
				if err := a.PutGrant(fmt.Sprintf("%s-%d", owner, i), f); err != nil {
					t.Fatal(err)
				}
			}
			put(0, "bob")
			for i := range forwardsPerPerson + 3 {
				put(i, "ann")
			}
			for i := range 3 {
				if _, ok := a.Grant(fmt.Sprintf("ann-%d", i)); ok {
					t.Errorf("grant %d is past the limit and stands", i)
				}
			}
			if _, ok := a.Grant("ann-3"); !ok {
				t.Error("a grant within the limit is gone")
			}
			if _, ok := a.Grant("bob-0"); !ok {
				t.Error("another person's grant made way")
			}
			if n := a.Grants(); n != forwardsPerPerson+1 {
				t.Errorf("%d grants are counted", n)
			}
		})
	}
}

// Codes and grants have a share of the Secret of their own: full of them, it still takes sign-ins, and past their share
// it is they that are refused.
func TestForwardsTakeNoRoomFromSessions(t *testing.T) {
	kv := newFakeKV()
	s := NewSharedStore(kv, fakeSealer{})
	owner := &Session{ID: "owner", K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)}
	if err := s.Create(owner); err != nil {
		t.Fatal(err)
	}
	big := aForward(owner.ID, "", time.Hour)
	big.Pod = strings.Repeat("p", 1<<10)
	var full error
	for i := 0; i < 2*maxSharedSessions && full == nil; i++ {
		big.Label = fmt.Sprint(i)
		big.Session = fmt.Sprintf("s%d", i)
		if err := s.Create(&Session{ID: big.Session, K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatalf("sign-in %d refused: %v", i, err)
		}
		full = s.PutGrant(fmt.Sprint(i), big)
	}
	if !errors.Is(full, ErrTooManyForwards) {
		t.Fatalf("the share has no end: %v", full)
	}
	used := 0
	for k, v := range kv.data {
		if strings.HasPrefix(k, forwardPrefix) {
			used += len(k) + len(v)
		}
	}
	if used > secretForwardBytes {
		t.Errorf("codes and grants take %d bytes", used)
	}
	// the sessions' budget does not count them
	rest := 0
	for k, v := range kv.data {
		if !strings.HasPrefix(k, forwardPrefix) {
			rest += len(k) + len(v)
		}
	}
	s.maxBytes = rest + 4<<10
	next := &Session{ID: "one-more", K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)}
	if err := s.Create(next); err != nil {
		t.Errorf("a sign-in was refused for the room grants take: %v", err)
	}
	renewed := *next
	renewed.K8sToken = "renewed"
	if err := s.Update(&renewed); err != nil {
		t.Errorf("a renewal was refused for the room grants take: %v", err)
	}
	if secretForwardBytes+maxSharedBytes >= 1<<20 {
		t.Error("the two shares pass what a Secret holds")
	}
}

// bulkKV counts the requests that remove several keys at once, and can fail them.
type bulkKV struct {
	*fakeKV
	calls int
	fail  bool
}

func (k *bulkKV) RemoveAll(ctx context.Context, keys ...string) error {
	k.calls++
	if k.fail {
		return errors.New("api down")
	}
	for _, key := range keys {
		if err := k.Remove(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

// The entries go in one request after the session, and failing to remove them changes no answer; the janitor gets them.
func TestAFailedCleanupChangesNoAnswerAndTheSweepFinishesIt(t *testing.T) {
	kv := &bulkKV{fakeKV: newFakeKV()}
	s := NewSharedStore(kv, fakeSealer{})
	if _, err := s.ForwardKey(); err != nil {
		t.Fatal(err)
	}
	sessions := func() *Session {
		sess := &Session{ID: NewSessionID(), K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)}
		if err := s.Create(sess); err != nil {
			t.Fatal(err)
		}
		for i := range 3 {
			if err := s.PutGrant(sess.ID+fmt.Sprint(i), aForward(sess.ID, fmt.Sprint(i), time.Hour)); err != nil {
				t.Fatal(err)
			}
		}
		return sess
	}
	one := sessions()
	if err := s.DeleteStrict(one.ID); err != nil {
		t.Fatal(err)
	}
	if kv.calls != 1 || len(entriesOf(t, s, one.ID)) != 0 {
		t.Errorf("%d requests, %d left", kv.calls, len(entriesOf(t, s, one.ID)))
	}
	two := sessions()
	kv.fail = true
	if ok, err := s.Revoke(Ref(two.ID)); !ok || err != nil {
		t.Errorf("revoke: %v %v", ok, err)
	}
	if _, ok := s.Get(two.ID); ok {
		t.Error("the session stands")
	}
	kv.fail = false
	s.sweep(t.Context())
	if n := len(entriesOf(t, s, two.ID)); n != 0 {
		t.Errorf("the sweep left %d", n)
	}
}

func TestTheMemoryJanitorDropsTheEntriesOfEndedSessions(t *testing.T) {
	s := NewMemoryStore()
	if err := s.Create(&Session{ID: "live", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"live", "gone"} {
		if err := s.PutGrant(id, aForward(id, "l", time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	s.mu.Lock()
	s.purgeLocked(time.Now())
	s.mu.Unlock()
	if _, ok := s.Grant("gone"); ok || s.Grants() != 1 {
		t.Errorf("%d grants", s.Grants())
	}
}
