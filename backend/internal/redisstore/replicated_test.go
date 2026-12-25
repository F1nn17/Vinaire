package redisstore

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/redis/go-redis/v9"
)

// replication answers INFO replication and WAIT in place of miniredis, which has neither.
type replication struct {
	replicas, acked int
	noInfo          bool
	waits           *int
}

func (replication) DialHook(next redis.DialHook) redis.DialHook { return next }

func (r replication) answer(c redis.Cmder) bool {
	switch cmd := c.(type) {
	case *redis.StringCmd:
		if cmd.Name() != "info" {
			return false
		}
		if r.noInfo {
			cmd.SetErr(errors.New("NOPERM this user has no permissions to run the 'info' command"))
		} else {
			cmd.SetVal(fmt.Sprintf("# Replication\r\nrole:master\r\nconnected_slaves:%d\r\n", r.replicas))
		}
		return true
	case *redis.Cmd:
		if cmd.Name() != "WAIT" && cmd.Name() != "wait" {
			return false
		}
		*r.waits++
		cmd.SetVal(int64(r.acked))
		return true
	}
	return false
}

func (r replication) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, c redis.Cmder) error {
		if r.answer(c) {
			return c.Err()
		}
		return next(ctx, c)
	}
}

func (r replication) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		var rest []redis.Cmder
		for _, c := range cmds {
			if !r.answer(c) {
				rest = append(rest, c)
			}
		}
		return next(ctx, rest)
	}
}

func TestARemovalIsConfirmedOnlyByEveryReplica(t *testing.T) {
	for _, tc := range []struct {
		name            string
		replicas, acked int
		noInfo, had     bool
		confirmed       bool
		waits           int
	}{
		{name: "no replica: unchanged", confirmed: true},
		{name: "the one replica answers", replicas: 1, acked: 1, confirmed: true, waits: 1},
		{name: "the one replica does not", replicas: 1, waits: 1},
		{name: "one of two answers", replicas: 2, acked: 1, waits: 1},
		{name: "it had a replica and has none now", had: true},
		{name: "the Redis will not say", noInfo: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, mr := newBackend(t, 10)
			ctx := context.Background()
			if err := b.Put(ctx, "s-a", []byte("v")); err != nil {
				t.Fatal(err)
			}
			waits := 0
			b.c.AddHook(replication{replicas: tc.replicas, acked: tc.acked, noInfo: tc.noInfo, waits: &waits})
			b.replicated = tc.had
			confirmed, err := b.RemoveReplicated(ctx, "s-a")
			if err != nil || confirmed != tc.confirmed || waits != tc.waits {
				t.Fatalf("confirmed=%v waits=%d err=%v", confirmed, waits, err)
			}
			if mr.HGet("t:sessions", "s-a") != "" {
				t.Fatal("the session is still stored")
			}
			checkCounters(t, mr)
		})
	}
}

// A group of removals is confirmed with one WAIT (audit VNR-27).
func TestAGroupOfRemovalsIsConfirmedByOneWait(t *testing.T) {
	for _, acked := range []int{1, 0} {
		b, mr := newBackend(t, 10)
		ctx := context.Background()
		keys := []string{"s-a", "s-b", "s-c"}
		for _, k := range keys {
			if err := b.Put(ctx, k, []byte("v")); err != nil {
				t.Fatal(err)
			}
		}
		waits := 0
		b.c.AddHook(replication{replicas: 1, acked: acked, waits: &waits})
		// only one is removed here: the pipeline of the WAIT makes every removal again
		if err := b.Remove(ctx, keys[0]); err != nil {
			t.Fatal(err)
		}
		if confirmed := b.ConfirmRemovals(ctx, keys...); confirmed != (acked == 1) || waits != 1 {
			t.Fatalf("acked=%d confirmed=%v waits=%d", acked, confirmed, waits)
		}
		for _, k := range keys {
			if mr.HGet("t:sessions", k) != "" {
				t.Fatalf("%s is still stored", k)
			}
		}
		checkCounters(t, mr)
	}
}
