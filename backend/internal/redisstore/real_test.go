package redisstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/f1nn17/vinaire/backend/internal/authn"
)

// Against a real Redis (REDIS_TEST_ADDR=host:port, no TLS, no password), because the optimistic transactions are the
// part a fake server can get wrong. Skipped when it is unset; the CI Go job starts one. With REDIS_TEST_ACL=1 the store
// signs in as the user of the documented ACL line (acl_test.go), made by the administrator connection.
func adminClient(t *testing.T) *redis.Client {
	t.Helper()
	addr := os.Getenv("REDIS_TEST_ADDR")
	if addr == "" {
		t.Skip("REDIS_TEST_ADDR is not set")
	}
	c := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func realBackend(t *testing.T) *Backend {
	t.Helper()
	admin := adminClient(t)
	o := Options{Addr: os.Getenv("REDIS_TEST_ADDR"), AllowInsecure: true, KeyPrefix: fmt.Sprintf("test-%d", time.Now().UnixNano()), MaxSessions: 100}
	if os.Getenv("REDIS_TEST_ACL") == "1" {
		// the line covers the keys of the default prefix, so that is the prefix; the tests don't run in parallel
		o.KeyPrefix, o.Username, o.Password = aclUser, aclUser, aclPassword
		documentedUser(t, admin)
	}
	clear := func() {
		ctx := context.Background()
		it := admin.Scan(ctx, 0, o.KeyPrefix+":sessions*", 100).Iterator()
		for it.Next(ctx) {
			admin.Del(ctx, it.Val())
		}
		if err := it.Err(); err != nil {
			t.Error(err)
		}
	}
	clear()
	t.Cleanup(clear)
	b, err := Connect(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

func TestRealRedisCapHoldsUnderRace(t *testing.T) {
	b := realBackend(t)
	ctx := context.Background()
	full := errors.New("full")
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			err := b.PutGuarded(ctx, fmt.Sprintf("s-%d", i), func(cur map[string][]byte) ([]byte, error) {
				if len(cur) >= 7 {
					return nil, full
				}
				return []byte("v"), nil
			})
			if err == nil {
				mu.Lock()
				won++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	snap, err := b.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap) != 7 || won != 7 {
		t.Fatalf("a cap of 7 gave won=%d stored=%d", won, len(snap))
	}
}

func TestRealRedisLeaseAndReplace(t *testing.T) {
	b := realBackend(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	var mu sync.Mutex
	holders := 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if ok, err := b.Claim(ctx, "l-x", fmt.Sprintf("h%d", i), time.Minute); err == nil && ok {
				mu.Lock()
				holders++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if holders != 1 {
		t.Fatalf("%d replicas hold one lease", holders)
	}
	_ = b.Put(ctx, "s-a", []byte("1"))
	_ = b.Remove(ctx, "s-a")
	if ok, _ := b.PutIfPresent(ctx, "s-a", []byte("2")); ok {
		t.Fatal("a removed session came back")
	}
}

// The failed-login script on a real Redis (miniredis only imitates Lua).
func TestRealRedisCountsFailedLogins(t *testing.T) {
	b := realBackend(t)
	ctx := context.Background()
	name := "count-test"
	_ = b.ForgetFailures(ctx, name)
	_ = b.c.Del(ctx, b.blockKey(name)).Err()
	var d time.Duration
	for i := 0; i < 5; i++ {
		var err error
		if d, err = b.CountFailure(ctx, name, 5, time.Minute, 2*time.Second, time.Minute); err != nil {
			t.Fatal(err)
		}
		if i < 4 && d != 0 {
			t.Fatalf("blocked after %d failures", i+1)
		}
	}
	if d != 2*time.Second {
		t.Fatalf("block %v", d)
	}
	left, err := b.CountFailure(ctx, name, 5, time.Minute, 2*time.Second, time.Minute)
	if err != nil || left <= 0 || left > 2*time.Second {
		t.Fatalf("while blocked: %v %v", left, err)
	}
	_ = b.c.Del(ctx, b.blockKey(name), b.blocksKey(name)).Err()
}

// Signing out removes the session's forwarded-app codes and grants in one call (RemoveAll, Roadmap Phase 174), and a
// revocation asks INFO and waits for the replicas.
func TestRealRedisSignOutRemovesForwardsAndAsksForReplicas(t *testing.T) {
	b := realBackend(t)
	ctx := context.Background()
	store := authn.NewSharedStore(b, sealer(t))
	s := &authn.Session{ID: authn.NewSessionID(), K8sToken: "tok-tok-tok-tok", Username: "someone", ExpiresAt: time.Now().Add(time.Hour)}
	if err := store.Create(s); err != nil {
		t.Fatal(err)
	}
	f := authn.Forward{Session: s.ID, Label: "l", Cluster: "c", Namespace: "n", Pod: "p", Scheme: "http", Port: 80,
		Issued: time.Now(), Expires: time.Now().Add(time.Minute)}
	if err := store.PutCode("the-code", f); err != nil {
		t.Fatal(err)
	}
	if err := store.PutGrant("the-grant", f); err != nil {
		t.Fatal(err)
	}
	if snap, err := b.Snapshot(ctx); err != nil || len(snap) != 3 {
		t.Fatalf("want a session, a code and a grant, got %d %v", len(snap), err)
	}
	if err := store.DeleteStrict(s.ID); err != nil {
		t.Fatal(err)
	}
	if snap, err := b.Snapshot(ctx); err != nil || len(snap) != 0 {
		t.Fatalf("left after signing out: %d %v", len(snap), err)
	}

	for _, k := range []string{"f-g-a", "f-c-a"} {
		if err := b.Put(ctx, k, []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.RemoveAll(ctx, "f-g-a", "f-c-a", "never-there"); err != nil {
		t.Fatal(err)
	}
	if snap, err := b.Snapshot(ctx); err != nil || len(snap) != 0 {
		t.Fatalf("RemoveAll left %d %v", len(snap), err)
	}

	// Without a replica there is nothing to wait for. Told that there is one, the store sends WAIT to the real Redis,
	// which answers that none took the write; a refused WAIT would be another error.
	waits := 0
	b.c.AddHook(oneReplica{waits: &waits})
	err := b.confirmRemovals(ctx, []string{"s-gone"})
	if err == nil || err.Error() != "0 of 1 replicas answered" || waits != 1 {
		t.Fatalf("waits=%d err=%v", waits, err)
	}
}

// oneReplica says in INFO that a replica is connected and lets everything else through, counting WAIT.
type oneReplica struct{ waits *int }

func (oneReplica) DialHook(next redis.DialHook) redis.DialHook { return next }

func (r oneReplica) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, c redis.Cmder) error {
		err := next(ctx, c)
		if cmd, ok := c.(*redis.StringCmd); ok && cmd.Name() == "info" && err == nil {
			cmd.SetVal(strings.Replace(cmd.Val(), "connected_slaves:0", "connected_slaves:1", 1))
		}
		return err
	}
}

func (r oneReplica) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		for _, c := range cmds {
			if strings.EqualFold(c.Name(), "wait") {
				*r.waits++
			}
		}
		return next(ctx, cmds)
	}
}
