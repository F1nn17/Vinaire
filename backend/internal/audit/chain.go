package audit

import (
	"bufio"
	"compress/gzip"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
)

// The audit trail is a hash chain (Roadmap Phase 123). Every record carries its sequence number, the hash of the
// record before it and its own hash, so an edited, removed or inserted record in the middle of the trail breaks the
// chain at that point and Verify says where. What it does and does not prove:
//
//   - a plain SHA-256 chain exposes accidental damage and edits by anyone who does not recompute the rest of the chain;
//     someone who can rewrite the whole volume can recompute it;
//   - with a key (AUDIT_CHAIN_KEY, kept outside the volume) the hash is an HMAC, and rewriting needs the key;
//   - removing the NEWEST records leaves a valid shorter chain: a copy of the trail elsewhere (the pod's stdout in a SIEM carries
//     every record with its seq and hash) is what shows the gap. Each replica writes its own chain.

// SetChainKey makes the chain an HMAC-SHA-256 under key (empty: a plain SHA-256 chain). Set it before the first Write.
func (l *Logger) SetChainKey(key []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.key = append([]byte(nil), key...)
}

func chainSum(key, body []byte) string {
	if len(key) > 0 {
		m := hmac.New(sha256.New, key)
		m.Write(body)
		return hex.EncodeToString(m.Sum(nil))
	}
	s := sha256.Sum256(body)
	return hex.EncodeToString(s[:])
}

func (l *Logger) sum(body []byte) string { return chainSum(l.key, body) }

const hashField = `,"hash":"`

// splitLine returns the record without its hash field (the bytes that were hashed) and the hash, or ok=false for a line
// that does not end in a hash field.
func splitLine(line []byte) (body []byte, hash string, ok bool) {
	i := strings.LastIndex(string(line), hashField)
	if i < 0 || !strings.HasSuffix(string(line), `"}`) || i+len(hashField) > len(line)-2 {
		return nil, "", false
	}
	h := string(line[i+len(hashField) : len(line)-2])
	if len(h) != 64 {
		return nil, "", false
	}
	return append(append([]byte(nil), line[:i]...), '}'), h, true
}

// resumeChain continues the chain from the last record on disk, so a restart does not start a new chain.
func (l *Logger) resumeChain() {
	if l.path == "" {
		return
	}
	files := l.logFiles() // newest first
	for _, f := range files {
		recs, err := readRecords(f)
		if err != nil || len(recs) == 0 {
			continue
		}
		for i := len(recs) - 1; i >= 0; i-- {
			if _, h, ok := splitLine(recs[i].line); ok {
				l.seq, l.last = recs[i].entry.Seq, h
				return
			}
		}
	}
}

type record struct {
	line  []byte
	entry Entry
}

func readRecords(path string) ([]record, error) {
	fh, err := os.Open(path) // #nosec G304 -- from the audit log's own directory listing, never from a request
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	var r io.Reader = fh
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(fh)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		r = gz
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	var out []record
	for sc.Scan() {
		line := append([]byte(nil), sc.Bytes()...)
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		var e Entry
		if json.Unmarshal(line, &e) != nil {
			out = append(out, record{line: line}) // unreadable: Verify reports it
			continue
		}
		out = append(out, record{line: line, entry: e})
	}
	return out, sc.Err()
}

// Break is where a chain stops being valid.
type Break struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Seq    uint64 `json:"seq,omitempty"`
	Reason string `json:"reason"`
}

// VerifyResult is the outcome of Verify.
type VerifyResult struct {
	Valid    bool      `json:"valid"`
	Records  int       `json:"records"`  // chained records checked
	Legacy   int       `json:"legacy"`   // records from before the chain existed (not covered)
	FirstSeq uint64    `json:"firstSeq"` // of the chained records
	LastSeq  uint64    `json:"lastSeq"`
	Keyed    bool      `json:"keyed"` // checked as HMAC
	Files    int       `json:"files"`
	Oldest   time.Time `json:"oldest,omitempty"`
	Newest   time.Time `json:"newest,omitempty"`
	Break    *Break    `json:"break,omitempty"`
	// Note says what a valid result does not prove.
	Note string `json:"note,omitempty"`
}

const verifyNote = "A valid chain shows no record was edited, removed or inserted in the middle. It cannot show that the newest records were cut off: compare lastSeq with the copy in your log system."

// Verify checks the whole trail, oldest file first. Records before the first chained one are counted as legacy; from the first
// chained record on every record must chain from the one before.
func (l *Logger) Verify() VerifyResult {
	l.mu.Lock()
	key := append([]byte(nil), l.key...)
	l.mu.Unlock()
	files := l.logFiles()
	// oldest first: logFiles is newest first by modification time
	sort.SliceStable(files, func(i, j int) bool { return i > j })
	return verifyFiles(files, key)
}

// VerifyFiles checks the given files, which must be in order, oldest first (the offline tool).
func VerifyFiles(files []string, key []byte) VerifyResult { return verifyFiles(files, key) }

func verifyFiles(files []string, key []byte) VerifyResult {
	res := VerifyResult{Valid: true, Keyed: len(key) > 0, Files: len(files), Note: verifyNote}
	prev, chained := "", false
	var lastSeq uint64
	fail := func(file string, line int, seq uint64, reason string) VerifyResult {
		res.Valid = false
		res.Break = &Break{File: file, Line: line, Seq: seq, Reason: reason}
		return res
	}
	for _, f := range files {
		recs, err := readRecords(f)
		if err != nil {
			return fail(f, 0, 0, "the file cannot be read: "+err.Error())
		}
		for i, rec := range recs {
			n := i + 1
			if rec.entry.Action == "" {
				return fail(f, n, 0, "a line that is not an audit record")
			}
			body, hash, ok := splitLine(rec.line)
			if !ok {
				if chained {
					return fail(f, n, rec.entry.Seq, "a record without a hash after the chain began")
				}
				res.Legacy++
				continue
			}
			if !chained {
				chained = true
				res.FirstSeq = rec.entry.Seq
				if rec.entry.Prev != "" {
					// the trail begins mid-chain (older files were rotated away): its first link is taken as given
					prev = rec.entry.Prev
				}
			}
			if rec.entry.Prev != prev {
				return fail(f, n, rec.entry.Seq, "the record does not follow the one before it (a record was removed, inserted or reordered)")
			}
			if lastSeq != 0 && rec.entry.Seq != lastSeq+1 {
				return fail(f, n, rec.entry.Seq, fmt.Sprintf("sequence jumps from %d to %d", lastSeq, rec.entry.Seq))
			}
			if want := chainSum(key, body); !hmac.Equal([]byte(want), []byte(hash)) {
				return fail(f, n, rec.entry.Seq, "the record's content does not match its hash (edited)")
			}
			prev, lastSeq = hash, rec.entry.Seq
			res.Records++
			res.LastSeq = lastSeq
			if res.Oldest.IsZero() || rec.entry.Time.Before(res.Oldest) {
				res.Oldest = rec.entry.Time
			}
			if rec.entry.Time.After(res.Newest) {
				res.Newest = rec.entry.Time
			}
		}
	}
	return res
}
