// Package audit gives Vinaire's write actions (Roadmap Phase 9) and secret
// reveals (Phase 6) a durable log sink, alongside the structured stdout
// slog line they already write — Phase 17's own risk note: an unbounded
// log file on a long-running pod is a real risk, so this rotates.
package audit

import (
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"time"

	"gopkg.in/natefinch/lumberjack.v2"
)

// Entry is one durable audit record.
type Entry struct {
	Time      time.Time `json:"time"`
	Action    string    `json:"action"`
	Namespace string    `json:"namespace"`
	Name      string    `json:"name"`
	// Identity is the name a person is shown under (a claim of the identity provider: it can be edited by the person and is not unique).
	// Subject and KubernetesUser are the stable ones (Roadmap Phase 118, audit VNR-14): Subject is Session.OwnerKey (a hash of issuer + subject,
	// or of the token), KubernetesUser the account the cluster sees. Older records carry neither.
	Identity       string         `json:"identity"`
	Subject        string         `json:"subject,omitempty"`
	KubernetesUser string         `json:"kubernetesUser,omitempty"`
	RemoteAddr     string         `json:"remoteAddr"`
	Detail         map[string]any `json:"detail,omitempty"`
	// Seq, Prev and Hash chain the records (Roadmap Phase 123, chain.go): Prev is the previous record's Hash, Hash covers
	// everything else on the line. Records written before the chain existed carry none. Keep Hash last: Verify strips it textually.
	Seq  uint64 `json:"seq,omitempty"`
	Prev string `json:"prev,omitempty"`
	Hash string `json:"hash,omitempty"`
}

// Reserved keys of the detail map that AuditBackground-style callers (which have no request) use to hand over the stable identity: they are
// lifted into Entry.Subject / Entry.KubernetesUser and are not part of the durable detail.
const (
	DetailSubject        = "_subject"
	DetailKubernetesUser = "_kubernetesUser"
)

// Logger appends audit Entries as JSON lines to a rotated log file.
type Logger struct {
	out  io.Writer
	path string // the live file, for reading the log back (query.go)

	mu   sync.Mutex // the chain: one record at a time, in order
	key  []byte     // optional HMAC key (SetChainKey); nil: a plain SHA-256 chain
	seq  uint64
	last string // Hash of the last record written ("" before the first)
}

// Retention policy (Phase 17's own risk note: decide this explicitly
// rather than let the file grow unbounded). 10MB per file, keep 5 rotated
// backups compressed, and drop anything older than 30 days regardless of
// count — generous for a narrow, three-action write surface (Phase 9) plus
// secret reveals, while still bounding total disk use on a long-running pod.
const (
	maxSizeMB   = 10
	maxBackups  = 5
	maxAgeDays  = 30
	compressOld = true
)

// NewLogger opens (creating if needed) a rotated audit log at path.
func NewLogger(path string) *Logger {
	l := &Logger{path: path, out: &lumberjack.Logger{
		Filename:   path,
		MaxSize:    maxSizeMB,
		MaxBackups: maxBackups,
		MaxAge:     maxAgeDays,
		Compress:   compressOld,
	}}
	l.resumeChain()
	return l
}

// Close releases the open log file (tests on Windows cannot remove a directory with an open file in it; a process may call it on shutdown).
func (l *Logger) Close() {
	if c, ok := l.out.(io.Closer); ok {
		_ = c.Close()
	}
}

// Write appends one audit entry. A write failure is logged but never
// propagated — a durable-audit-log hiccup must not block the write action
// that triggered it from completing; the stdout slog line (written
// alongside every call to this) remains the fallback record.
func (l *Logger) Write(e Entry) {
	e.Time = time.Now().UTC()
	l.mu.Lock()
	defer l.mu.Unlock()
	e.Seq, e.Prev, e.Hash = l.seq+1, l.last, ""
	data, err := json.Marshal(e)
	if err != nil {
		slog.Error("audit: marshal entry failed", "error", err)
		return
	}
	hash := l.sum(data)
	line := append(data[:len(data)-1:len(data)-1], []byte(`,"hash":"`+hash+`"}`+"\n")...)
	if _, err := l.out.Write(line); err != nil {
		slog.Error("audit: write entry failed", "error", err)
		return // the chain does not advance past a record that was not written
	}
	l.seq, l.last = e.Seq, hash
	// the chain position on stdout too: a copy in a log system is what shows records cut off the end of the file (chain.go)
	slog.Info("audit chain", "seq", e.Seq, "hash", hash, "action", e.Action)
}
