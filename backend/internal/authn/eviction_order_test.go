package authn

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// Sessions stored by an earlier version have no sign-in time: they are older than any that has one, and among themselves
// the one that expires first goes first. A renewal (Update) must not give a session a later age.
func TestSessionsWithoutASignInTimeAreEndedFirstAndARenewalKeepsTheAge(t *testing.T) {
	old := snapshotTTL
	snapshotTTL = 0
	t.Cleanup(func() { snapshotTTL = old })

	for name, store := range map[string]Store{"memory": NewMemoryStore(), "shared": NewSharedStore(newFakeKV(), fakeSealer{})} {
		t.Run(name, func(t *testing.T) {
			m := &Manager{Sessions: store, MaxSessionsPerIdentity: 4}
			now := time.Now().Truncate(time.Second)
			// stored as an earlier version did: straight into the store, no sign-in time
			legacy := func(id string, expiresIn time.Duration) {
				if err := store.Create(&Session{ID: id, K8sToken: "one-token", ExpiresAt: now.Add(expiresIn)}); err != nil {
					t.Fatal(err)
				}
			}
			signIn := func(id string) {
				if err := m.create(&Session{ID: id, K8sToken: "one-token", ExpiresAt: now.Add(time.Hour)}); err != nil {
					t.Fatal(err)
				}
				time.Sleep(3 * time.Millisecond)
			}
			alive := func(want ...string) {
				t.Helper()
				var got []string
				for _, id := range []string{"legacy-late", "legacy-soon", "first", "second", "third", "fourth", "fifth", "sixth"} {
					if _, ok := store.Get(id); ok {
						got = append(got, id)
					}
				}
				if !slices.Equal(got, want) {
					t.Fatalf("alive %v, want %v", got, want)
				}
			}
			legacy("legacy-late", 3*time.Hour)
			legacy("legacy-soon", 2*time.Hour) // still later than every new one
			signIn("first")
			signIn("second")
			signIn("third")
			alive("legacy-late", "first", "second", "third")
			signIn("fourth")
			alive("first", "second", "third", "fourth")

			cur, ok := store.Get("first")
			if !ok {
				t.Fatal("no first session")
			}
			renewed := *cur
			renewed.ExpiresAt = now.Add(5 * time.Hour)
			if err := store.Update(&renewed); err != nil {
				t.Fatal(err)
			}
			signIn("fifth")
			alive("second", "third", "fourth", "fifth")
		})
	}
}

// Every sign-in with one pasted token has the same ExpiresAt (the token's exp), so the expiry says nothing about which
// session is the oldest. The one signed in first must go, then the second, on whichever replica the sign-in lands.
func TestTheSessionLimitEndsTheOneSignedInFirst(t *testing.T) {
	old := snapshotTTL
	snapshotTTL = 0
	t.Cleanup(func() { snapshotTTL = old })

	stores := map[string]func() []Store{
		"memory": func() []Store { return []Store{NewMemoryStore()} },
		"shared, two replicas": func() []Store {
			kv := newFakeKV()
			return []Store{NewSharedStore(kv, fakeSealer{}), NewSharedStore(kv, fakeSealer{})}
		},
	}
	for name, build := range stores {
		t.Run(name, func(t *testing.T) {
			var replicas []*Manager
			for _, s := range build() {
				replicas = append(replicas, &Manager{Sessions: s})
			}
			exp := time.Now().Add(time.Hour).Truncate(time.Second)
			var ids []string
			signIn := func() {
				sess := &Session{ID: NewSessionID(), K8sToken: "one-token", ExpiresAt: exp}
				if err := replicas[len(ids)%len(replicas)].create(sess); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, sess.ID)
				time.Sleep(3 * time.Millisecond) // two sign-ins never share a moment
			}
			for range defaultMaxSessionsPerIdentity {
				signIn()
			}
			for ended := 1; ended <= 5; ended++ {
				signIn()
				var gone []string
				for i, id := range ids {
					if _, ok := replicas[0].Sessions.Get(id); !ok {
						gone = append(gone, fmt.Sprint(i+1))
					}
				}
				var want []string
				for i := range ended {
					want = append(want, fmt.Sprint(i+1))
				}
				if fmt.Sprint(gone) != fmt.Sprint(want) {
					t.Fatalf("after sign-in %d the ended sessions are %v, want %v", len(ids), gone, want)
				}
			}
		})
	}
}
