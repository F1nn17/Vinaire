package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Roadmap Phase 143 (CodeQL go/log-injection): names from a request reach the log as values of slog's text or JSON handler,
// which quote a line break, so a request can't write a line of its own. Both halves are held here: what the handler does,
// and that nothing outside cmd/ writes the log any other way.
func TestAValueFromARequestCannotForgeALogLine(t *testing.T) {
	const forged = "pod\nlevel=ERROR msg=\"forged\"\r\ntime=2026-01-01"
	var text, json bytes.Buffer
	for _, c := range []struct {
		out *bytes.Buffer
		h   slog.Handler
	}{{&text, slog.NewTextHandler(&text, nil)}, {&json, slog.NewJSONHandler(&json, nil)}} {
		slog.New(c.h).With("cluster", forged).Warn("refused "+forged, "name", forged, forged, "x", "error", os.ErrNotExist)
		got := c.out.String()
		if strings.Count(got, "\n") != 1 || strings.Contains(got, "\r") {
			t.Errorf("a value broke out of its record:\n%q", got)
		}
	}
}

func TestTheLogIsWrittenOnlyThroughSlog(t *testing.T) {
	plain := regexp.MustCompile(`(?m)^\s*(import\s+)?"log"$|\bslog\.NewLogLogger\b|\bfmt\.Print(f|ln)?\(`)
	err := filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (path == "cmd" || path == "integration") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if m := plain.Find(bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))); m != nil {
			t.Errorf("%s writes around slog's quoting: %s", path, strings.TrimSpace(string(m)))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
