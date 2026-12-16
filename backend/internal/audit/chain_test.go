package audit

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func newChainLogger(t *testing.T) (*Logger, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit.log")
	l := NewLogger(path)
	t.Cleanup(l.Close)
	return l, path
}

func write(l *Logger, n int) {
	for i := 0; i < n; i++ {
		l.Write(Entry{Action: "restart", Namespace: "prod", Name: "api", Identity: "ann", Detail: map[string]any{"i": i, "html": "<b>&"}})
	}
}

func lines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

func put(t *testing.T, path string, ls []string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(ls, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAnUntouchedTrailVerifies(t *testing.T) {
	l, _ := newChainLogger(t)
	write(l, 5)
	r := l.Verify()
	if !r.Valid || r.Records != 5 || r.LastSeq != 5 || r.Break != nil {
		t.Fatalf("%+v", r)
	}
}

func TestAnEditedRecordBreaksTheChainAtThatRecord(t *testing.T) {
	l, path := newChainLogger(t)
	write(l, 5)
	ls := lines(t, path)
	ls[2] = strings.Replace(ls[2], `"identity":"ann"`, `"identity":"bob"`, 1)
	put(t, path, ls)
	r := l.Verify()
	if r.Valid || r.Break == nil || r.Break.Line != 3 || !strings.Contains(r.Break.Reason, "edited") {
		t.Fatalf("%+v %+v", r, r.Break)
	}
}

func TestARemovedOrInsertedRecordIsFound(t *testing.T) {
	l, path := newChainLogger(t)
	write(l, 5)
	ls := lines(t, path)
	put(t, path, append(append([]string{}, ls[:2]...), ls[3:]...)) // record 3 removed
	if r := l.Verify(); r.Valid || r.Break == nil || r.Break.Line != 3 {
		t.Fatalf("removed: %+v", r)
	}
	put(t, path, append(append(append([]string{}, ls[:3]...), ls[1]), ls[3:]...)) // record 2 repeated
	if r := l.Verify(); r.Valid {
		t.Fatalf("inserted: %+v", r)
	}
}

// Someone with the whole volume can recompute a plain chain; with a key they cannot.
func TestAKeyedChainCannotBeRecomputedWithoutTheKey(t *testing.T) {
	l, path := newChainLogger(t)
	l.SetChainKey([]byte("a-key-kept-outside-the-volume"))
	write(l, 3)
	if r := l.Verify(); !r.Valid || !r.Keyed {
		t.Fatalf("%+v", r)
	}
	// the same trail read without the key is not valid
	if r := VerifyFiles([]string{path}, nil); r.Valid {
		t.Fatal("a keyed trail verified without its key")
	}
	if r := VerifyFiles([]string{path}, []byte("another key entirely")); r.Valid {
		t.Fatal("a keyed trail verified under the wrong key")
	}
	// an attacker who rewrites a record and recomputes with a plain SHA-256 is not accepted either
	forged, _ := newChainLogger(t)
	write(forged, 3)
	forgedPath := forged.path
	if r := VerifyFiles([]string{forgedPath}, []byte("a-key-kept-outside-the-volume")); r.Valid {
		t.Fatal("a plain chain was accepted as a keyed one")
	}
}

func TestARestartContinuesTheChain(t *testing.T) {
	l, path := newChainLogger(t)
	write(l, 3)
	l.Close()
	again := NewLogger(path)
	t.Cleanup(again.Close)
	write(again, 2)
	r := again.Verify()
	if !r.Valid || r.Records != 5 || r.LastSeq != 5 {
		t.Fatalf("%+v %+v", r, r.Break)
	}
}

func TestRecordsFromBeforeTheChainAreLegacyNotFailures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	old := `{"time":"2026-01-01T00:00:00Z","action":"restart","namespace":"a","name":"b","identity":"x","remoteAddr":""}`
	if err := os.WriteFile(path, []byte(old+"\n"+old+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := NewLogger(path)
	t.Cleanup(l.Close)
	write(l, 2)
	r := l.Verify()
	if !r.Valid || r.Legacy != 2 || r.Records != 2 {
		t.Fatalf("%+v %+v", r, r.Break)
	}
	// but an unchained record AFTER the chain began is a break
	ls := lines(t, path)
	put(t, path, append(ls, old))
	if r := l.Verify(); r.Valid {
		t.Fatal("an unchained record after the chain was accepted")
	}
}

func TestConcurrentWritesKeepOneChain(t *testing.T) {
	l, _ := newChainLogger(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); write(l, 25) }()
	}
	wg.Wait()
	if r := l.Verify(); !r.Valid || r.Records != 200 {
		t.Fatalf("%+v %+v", r, r.Break)
	}
}

// Rotation splits the trail into files; the chain runs across them.
func TestTheChainRunsAcrossFiles(t *testing.T) {
	l, path := newChainLogger(t)
	write(l, 6)
	ls := lines(t, path)
	dir := filepath.Dir(path)
	a, b := filepath.Join(dir, "audit-1.log"), filepath.Join(dir, "audit-2.log")
	put(t, a, ls[:3])
	put(t, b, ls[3:])
	if r := VerifyFiles([]string{a, b}, nil); !r.Valid || r.Records != 6 {
		t.Fatalf("%+v %+v", r, r.Break)
	}
	if r := VerifyFiles([]string{b, a}, nil); r.Valid {
		t.Fatal("files in the wrong order verified")
	}
	// the older files rotated away: the trail begins mid-chain and still verifies from there
	if r := VerifyFiles([]string{b}, nil); !r.Valid || r.Records != 3 {
		t.Fatalf("%+v %+v", r, r.Break)
	}
}

func TestAWriteThatFailsDoesNotAdvanceTheChain(t *testing.T) {
	l, _ := newChainLogger(t)
	write(l, 2)
	real := l.out
	l.out = failingWriter{}
	write(l, 1) // lost, and must leave no gap
	l.out = real
	write(l, 1)
	if r := l.Verify(); !r.Valid || r.Records != 3 || r.LastSeq != 3 {
		t.Fatalf("%+v %+v", r, r.Break)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

// splitLine reads lines from a file an attacker may have edited: it must never panic, and a line it accepts always yields
// a 64-character hash and a body that is the line without its hash field.
func FuzzSplitLine(f *testing.F) {
	f.Add([]byte(`{"action":"a","hash":"` + strings.Repeat("a", 64) + `"}`))
	f.Add([]byte(`{"detail":{"x":",\"hash\":\"y"},"hash":"` + strings.Repeat("b", 64) + `"}`))
	f.Add([]byte(`,"hash":"`))
	f.Add([]byte(`"}`))
	f.Add([]byte(`,"hash":"}`)) // the hash field and the closing quote-brace overlap

	f.Fuzz(func(t *testing.T, line []byte) {
		body, hash, ok := splitLine(line)
		if !ok {
			return
		}
		if len(hash) != 64 || len(body) == 0 || body[len(body)-1] != '}' {
			t.Fatalf("accepted a malformed line: body %q hash %q", body, hash)
		}
	})
}
