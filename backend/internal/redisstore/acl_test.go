package redisstore

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/redis/go-redis/v9"
)

// The one-line Redis ACL user the documentation gives (Roadmap Phase 177, audit VNR-29). The line is read out of the
// documents, never repeated here: CI runs it on Redis 7.0 and 7.4 (REDIS_TEST_ACL=1) and every real-Redis test of this
// package then works as that user.

const (
	aclUser     = "vinaire"
	aclPassword = "CHANGE-ME"
	// what the documents offer on top of the line from Redis 7.2 on
	aclOptional = "+client|setinfo"
)

var aclDocuments = []string{"README.md", "README.ru.md", "docs/session-store.md", "docs/session-store.ru.md"}

// documentedACLLine returns the line, and fails unless each document has it exactly once and all four are the same.
func documentedACLLine(t *testing.T) string {
	t.Helper()
	first := ""
	for _, doc := range aclDocuments {
		raw, err := os.ReadFile("../../../" + doc)
		if err != nil {
			t.Fatal(err)
		}
		var found []string
		for _, line := range strings.Split(string(raw), "\n") {
			if line = strings.TrimSpace(line); strings.HasPrefix(line, "ACL SETUSER "+aclUser+" reset ") {
				found = append(found, line)
			}
		}
		if len(found) != 1 {
			t.Fatalf("%s: want the ACL line exactly once, found %d", doc, len(found))
		}
		if first == "" {
			first = found[0]
		} else if found[0] != first {
			t.Fatalf("%s has another ACL line than %s:\n%s\n%s", doc, aclDocuments[0], found[0], first)
		}
	}
	return first
}

func TestTheACLLineIsTheSameInEveryDocumentAndWorksBefore72(t *testing.T) {
	line := documentedACLLine(t)
	// Redis 7.0 refuses the whole command for a subcommand it doesn't know, and changes no rights
	if strings.Contains(line, "setinfo") {
		t.Errorf("the line names a command that Redis 7.0 doesn't have: %s", line)
	}
}

// redisVersion is the server's major and minor version.
func redisVersion(t *testing.T, admin *redis.Client) (int, int) {
	t.Helper()
	info, err := admin.Info(context.Background(), "server").Result()
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(info, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "redis_version:"); ok {
			parts := strings.Split(v, ".")
			if len(parts) >= 2 {
				major, err1 := strconv.Atoi(parts[0])
				minor, err2 := strconv.Atoi(parts[1])
				if err1 == nil && err2 == nil {
					return major, minor
				}
			}
		}
	}
	t.Fatal("no redis_version in INFO server")
	return 0, 0
}

// documentedUser makes the user of the documents on a Redis, with the documented command and nothing else, and checks
// at the end that the Redis refused that user nothing but the optional client name.
func documentedUser(t *testing.T, admin *redis.Client) {
	t.Helper()
	ctx := context.Background()
	words := strings.Fields(documentedACLLine(t)) // ACL SETUSER <name> <rules…>
	if err := admin.ACLSetUser(ctx, words[2], words[3:]...).Err(); err != nil {
		t.Fatalf("the documented line is refused: %v", err)
	}
	if err := admin.ACLLogReset(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		entries, err := admin.ACLLog(ctx, 128).Result()
		if err != nil {
			t.Error(err)
		}
		for _, e := range entries {
			if e.Username == aclUser && !strings.EqualFold(e.Object, "client|setinfo") {
				t.Errorf("Redis refused the documented user %q (%s)", e.Object, e.Reason)
			}
		}
		if err := admin.ACLDelUser(ctx, aclUser).Err(); err != nil {
			t.Error(err)
		}
	})
}

func TestRealRedisACLOptionalClientNameNeeds72(t *testing.T) {
	admin := adminClient(t)
	if os.Getenv("REDIS_TEST_ACL") != "1" {
		t.Skip("REDIS_TEST_ACL is not set")
	}
	documentedUser(t, admin)
	major, minor := redisVersion(t, admin)
	err := admin.ACLSetUser(context.Background(), aclUser, aclOptional).Err()
	if has := major > 7 || major == 7 && minor >= 2; has != (err == nil) {
		t.Errorf("Redis %d.%d: %s gave %v", major, minor, aclOptional, err)
	}
}
