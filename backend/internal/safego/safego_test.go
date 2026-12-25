package safego

import (
	"bytes"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func TestAPanicIsStoppedReportedAndNeverQuoted(t *testing.T) {
	log := captureLog(t)
	seen := make(chan string, 3)
	SetObserver(func(where string) { seen <- where })
	t.Cleanup(func() { SetObserver(nil) })

	for _, v := range []any{"token-SECRET-1", errors.New("manifest SECRET-2")} {
		func() {
			defer Recover(Stream)
			panic(v)
		}()
	}
	done := make(chan struct{})
	Go(GitOps, func() {
		defer close(done)
		var m map[string]int
		m["SECRET-3"] = 1
	})
	<-done
	places := []string{<-seen, <-seen, <-seen} // the report runs after f's own deferred calls
	out := log.String()
	if strings.Contains(out, "SECRET") {
		t.Fatalf("the panic value is in the log: %s", out)
	}
	for _, want := range []string{"where=stream", "where=gitops", "a value of type string", "a value of type *errors.errorString", "assignment to entry in nil map", "safego_test.go"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q: %s", want, out)
		}
	}
	if !slices.Equal(places, []string{Stream, Stream, GitOps}) {
		t.Error(places)
	}
}
