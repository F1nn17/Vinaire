package redisstore_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/redisstore"
)

// The drill "revoke a session and take the Redis primary away at once" (Roadmap Phase 146): how often does the revoked session
// come back on the promoted replica, with min-replicas-to-write 1 and without? It runs Vinaire's own session code
// (authn.SharedStore over this package) against a real primary and replica in two Docker containers: the primary is killed with
// SIGKILL right after the revoke is acknowledged, the replica is promoted (what Sentinel does) and asked for the session.
//
//	REDIS_FAILOVER_DRILL=1 [DRILL_TRIALS=20] [DRILL_REPORT=file.md] go test -run TestDrillRevokeThenFailover -v -timeout 60m ./internal/redisstore/
//
// It needs Docker and creates and removes containers and a network named vinaire-drill-*.
func TestDrillRevokeThenFailover(t *testing.T) {
	if os.Getenv("REDIS_FAILOVER_DRILL") != "1" {
		t.Skip("REDIS_FAILOVER_DRILL is not set")
	}
	trials := 20
	if v := os.Getenv("DRILL_TRIALS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("DRILL_TRIALS=%q", v)
		}
		trials = n
	}
	d := newDrill(t)

	const maxLag = 3 // min-replicas-max-lag of the drill, seconds (Redis' default is 10: the window is that much wider)
	scenarios := []struct {
		name  string
		fault string        // "", "delay" (500 ms to the replica), "cut" (nothing reaches the replica)
		wait  time.Duration // between the fault and the revoke
	}{
		{"healthy link", "", 0},
		{"replica 500 ms behind", "delay", time.Second},
		{"link to the replica cut 0.5 s before the revoke", "cut", 500 * time.Millisecond},
		{fmt.Sprintf("link to the replica cut %d s before the revoke (past max-lag %d s)", maxLag+3, maxLag), "cut", (maxLag + 3) * time.Second},
	}

	type result struct{ trials, accepted, refused, lost, confirmed, confirmedLost int }
	var report strings.Builder
	report.WriteString("## Revoke, then the Redis primary is killed at once\n\n")
	report.WriteString("| Situation | min-replicas-to-write | Trials | Revoke accepted | Revoke refused (the admin is told) | Accepted and then lost (the session works again) | Reported as confirmed by the replica | Confirmed and then lost |\n|---|---|---|---|---|---|---|---|\n")
	for _, sc := range scenarios {
		for _, minReplicas := range []int{0, 1} {
			var res result
			for i := 0; i < trials; i++ {
				began := time.Now()
				accepted, confirmed, lost := d.trial(t, minReplicas, maxLag, sc.fault, sc.wait)
				t.Logf("%s / %d: accepted=%v confirmed=%v lost=%v (%s)", sc.name, minReplicas, accepted, confirmed, lost, time.Since(began).Round(time.Second))
				if confirmed {
					res.confirmed++
					if lost {
						res.confirmedLost++
					}
				}
				res.trials++
				switch {
				case !accepted:
					res.refused++
				case lost:
					res.accepted++
					res.lost++
				default:
					res.accepted++
				}
			}
			fmt.Fprintf(&report, "| %s | %d | %d | %d | %d | %d | %d | %d |\n", sc.name, minReplicas, res.trials, res.accepted, res.refused, res.lost, res.confirmed, res.confirmedLost)
			t.Logf("%s, min-replicas-to-write %d: %+v", sc.name, minReplicas, res)
			// what Vinaire promises (owner decision of 2026-12-25): a revocation it reports as done is on the replica
			if res.confirmedLost != 0 {
				t.Errorf("%s: %d revocations were reported as confirmed and then lost", sc.name, res.confirmedLost)
			}
			if sc.fault == "" && res.confirmed != res.trials {
				t.Errorf("%s: only %d of %d revocations on a healthy link were confirmed", sc.name, res.confirmed, res.trials)
			}
			if sc.fault == "cut" && res.confirmed != 0 {
				t.Errorf("%s: %d revocations were confirmed although nothing reached the replica", sc.name, res.confirmed)
			}
			// the one thing min-replicas-to-write promises: past max-lag no revoke is acknowledged that only the primary has
			if minReplicas == 1 && sc.wait > maxLag*time.Second && res.accepted != 0 {
				t.Errorf("%s: %d revokes were accepted although no replica had answered for longer than max-lag", sc.name, res.accepted)
			}
		}
	}

	report.WriteString("\n### The price: the replica is gone (and the primary is fine)\n\n| min-replicas-to-write | New login | Revoke |\n|---|---|---|\n")
	for _, minReplicas := range []int{0, 1} {
		login, revoke := d.withoutReplica(t, minReplicas, maxLag)
		fmt.Fprintf(&report, "| %d | %s | %s |\n", minReplicas, login, revoke)
		wantLogin, wantRevoke := "accepted", "accepted, not confirmed"
		if minReplicas == 1 {
			wantLogin, wantRevoke = "refused", "refused"
		}
		if login != wantLogin || revoke != wantRevoke {
			t.Errorf("min-replicas-to-write %d without a replica: login %s, revoke %s, expected %s and %s", minReplicas, login, revoke, wantLogin, wantRevoke)
		}
	}
	fmt.Fprintf(&report, "\nmin-replicas-max-lag %d s; %s; `docker kill` of the primary started right after the acknowledgement (it took %s on average).\n",
		maxLag, d.version(t), d.averageKill())
	t.Log("\n" + report.String())
	if f := os.Getenv("DRILL_REPORT"); f != "" {
		if err := os.WriteFile(f, []byte(report.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

const (
	drillNet     = "vinaire-drill-net"
	drillPrimary = "vinaire-drill-primary"
	drillReplica = "vinaire-drill-replica"
	drillTools   = "vinaire-drill-tools"
)

type drill struct {
	image    string
	sealer   *clusters.Cipher
	killTime time.Duration
	kills    int
}

// docker runs one docker command, bounded: a daemon that hangs fails the drill instead of stopping it silently.
func docker(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	began := time.Now()
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if d := time.Since(began); d > 20*time.Second {
		fmt.Printf("drill: docker %s took %s\n", args[0], d.Round(time.Second))
	}
	if err != nil {
		return string(out), fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func must(t *testing.T, args ...string) string {
	t.Helper()
	out, err := docker(args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func newDrill(t *testing.T) *drill {
	image := os.Getenv("REDIS_IMAGE")
	if image == "" {
		image = "redis@sha256:7f7d30b7fdd09467bac58198a1f166dd69789d348d4fe859cccb20e0cf287fbe"
	}
	cipher, err := clusters.NewCipher([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	d := &drill{image: image, sealer: cipher}
	// a tool image with tc and iptables, run in the primary's network namespace
	build := exec.Command("docker", "build", "-q", "-t", drillTools, "-")
	build.Stdin = strings.NewReader("FROM " + image + "\nRUN apk add --no-cache iproute2 iptables\n")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("tool image: %v: %s", err, out)
	}
	_, _ = docker("network", "create", drillNet)
	t.Cleanup(func() {
		_, _ = docker("rm", "-f", drillPrimary, drillReplica)
		_, _ = docker("network", "rm", drillNet)
	})
	return d
}

func (d *drill) version(t *testing.T) string {
	return must(t, "run", "--rm", d.image, "redis-server", "--version")[:len("Redis server v=0.0.0")]
}

func (d *drill) averageKill() time.Duration {
	if d.kills == 0 {
		return 0
	}
	return (d.killTime / time.Duration(d.kills)).Round(time.Millisecond)
}

func client(t *testing.T, container string) *redis.Client {
	t.Helper()
	addr := strings.Split(must(t, "port", container, "6379/tcp"), "\n")[0]
	c := redis.NewClient(&redis.Options{Addr: addr, MaxRetries: -1, ReadTimeout: 5 * time.Second, DialTimeout: 5 * time.Second})
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// start makes a fresh primary and replica and waits until the replica acknowledges the stream.
func (d *drill) start(t *testing.T, minReplicas, maxLag int) (primary, replica *redis.Client) {
	t.Helper()
	_, _ = docker("rm", "-f", drillPrimary, drillReplica)
	must(t, "run", "-d", "--name", drillPrimary, "--network", drillNet, "-p", "127.0.0.1::6379", d.image, "redis-server",
		"--save", "", "--protected-mode", "no", "--repl-diskless-sync-delay", "0",
		"--min-replicas-to-write", strconv.Itoa(minReplicas), "--min-replicas-max-lag", strconv.Itoa(maxLag))
	must(t, "run", "-d", "--name", drillReplica, "--network", drillNet, "-p", "127.0.0.1::6379", d.image, "redis-server",
		"--save", "", "--protected-mode", "no", "--replicaof", drillPrimary, "6379")
	primary, replica = client(t, drillPrimary), client(t, drillReplica)
	ctx := context.Background()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		info, err := primary.Info(ctx, "replication").Result()
		if err == nil && strings.Contains(info, "state=online") && (strings.Contains(info, "lag=0") || strings.Contains(info, "lag=1")) {
			// with min-replicas-to-write the primary counts the replica only from its next cron run
			if minReplicas == 0 || primary.Set(ctx, "drill:ready", 1, 0).Err() == nil {
				return primary, replica
			}
		}
		if time.Now().After(end) {
			t.Fatalf("the replica did not come up: %v %s", err, info)
		}
	}
}

// replicaIP is what the primary's packets to the replica are matched on.
func replicaIP(t *testing.T) string {
	return must(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", drillReplica)
}

func (d *drill) inPrimaryNet(t *testing.T, script string) {
	t.Helper()
	must(t, "run", "--rm", "--net", "container:"+drillPrimary, "--cap-add", "NET_ADMIN", drillTools, "sh", "-ec", script)
}

func (d *drill) fault(t *testing.T, kind string) {
	ip := replicaIP(t)
	switch kind {
	case "delay":
		d.inPrimaryNet(t, "tc qdisc add dev eth0 root handle 1: prio && tc qdisc add dev eth0 parent 1:3 handle 30: netem delay 500ms && "+
			"tc filter add dev eth0 protocol ip parent 1:0 prio 3 u32 match ip dst "+ip+"/32 flowid 1:3")
	case "cut":
		d.inPrimaryNet(t, "iptables -I OUTPUT -d "+ip+" -j DROP && iptables -I INPUT -s "+ip+" -j DROP")
	}
}

func (d *drill) login(t *testing.T, store *authn.SharedStore) (*authn.Session, error) {
	t.Helper()
	s := &authn.Session{ID: authn.NewSessionID(), K8sToken: "drill-token", Username: "drill", ExpiresAt: time.Now().Add(time.Hour)}
	return s, store.Create(s)
}

// vinaire is the store as main.go builds it (Connect, which learns whether the Redis has a replica).
func (d *drill) vinaire(t *testing.T, container string) *authn.SharedStore {
	t.Helper()
	addr := strings.Split(must(t, "port", container, "6379/tcp"), "\n")[0]
	b, err := redisstore.Connect(context.Background(), redisstore.Options{Addr: addr, AllowInsecure: true, KeyPrefix: "drill", MaxSessions: 100})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return authn.NewSharedStore(b, d.sealer)
}

// trial: a session both Redis have, the fault, the revoke, SIGKILL of the primary, promotion. lost: the replica still has the session.
func (d *drill) trial(t *testing.T, minReplicas, maxLag int, fault string, wait time.Duration) (accepted, confirmed, lost bool) {
	t.Helper()
	ctx := context.Background()
	primary, replica := d.start(t, minReplicas, maxLag)
	store := d.vinaire(t, drillPrimary)
	s, err := d.login(t, store)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if n, err := primary.Wait(ctx, 1, 5*time.Second).Result(); err != nil || n != 1 {
		t.Fatalf("the login did not reach the replica: %d %v", n, err)
	}
	if fault != "" {
		d.fault(t, fault)
		time.Sleep(wait)
	}
	ok, err := store.Revoke(authn.Ref(s.ID))
	confirmed = err == nil
	if err != nil && !errors.Is(err, authn.ErrNotReplicated) {
		if !errors.Is(err, authn.ErrStoreUnavailable) {
			t.Fatalf("revoke: %v", err)
		}
		if _, still := store.Get(s.ID); !still {
			t.Fatal("a refused revoke ended the session")
		}
		return false, false, false
	}
	if !ok {
		t.Fatal("revoke: no such session")
	}
	began := time.Now()
	must(t, "kill", drillPrimary)
	d.killTime += time.Since(began)
	d.kills++
	if err := replica.SlaveOf(ctx, "NO", "ONE").Err(); err != nil {
		t.Fatalf("promote: %v", err)
	}
	after := authn.NewSharedStore(redisstore.New(replica, "drill", 100), d.sealer)
	_, back := after.Get(s.ID)
	// Get says "no" also when the store cannot be read: the hash itself must agree
	n, err := replica.HLen(ctx, "drill:sessions").Result()
	if err != nil || back != (n == 1) {
		t.Fatalf("the replica holds %d sessions (%v) but the session is admitted: %v", n, err, back)
	}
	return true, confirmed, back
}

// withoutReplica: what min-replicas-to-write costs when the replica is down.
func (d *drill) withoutReplica(t *testing.T, minReplicas, maxLag int) (login, revoke string) {
	t.Helper()
	d.start(t, minReplicas, maxLag)
	store := d.vinaire(t, drillPrimary)
	s, err := d.login(t, store)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	must(t, "rm", "-f", drillReplica)
	time.Sleep(time.Duration(maxLag+2) * time.Second)
	word := func(err error) string {
		if errors.Is(err, authn.ErrNotReplicated) {
			return "accepted, not confirmed"
		}
		if err != nil {
			return "refused"
		}
		return "accepted"
	}
	_, lerr := d.login(t, store)
	_, rerr := store.Revoke(authn.Ref(s.ID))
	return word(lerr), word(rerr)
}
