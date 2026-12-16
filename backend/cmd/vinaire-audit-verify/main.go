// Command vinaire-audit-verify checks the hash chain of Vinaire's audit trail offline (Roadmap Phase 123): point it at the
// files of one replica, oldest first, e.g. a copy taken off the volume or from a backup.
//
//	AUDIT_CHAIN_KEY=... vinaire-audit-verify audit-2026-12-01.log.gz audit-2026-12-08.log audit.log
//
// It prints the result and exits 0 only for a valid chain. It reads the files and nothing else.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/f1nn17/vinaire/backend/internal/audit"
)

func main() {
	files := os.Args[1:]
	if len(files) == 0 {
		fmt.Fprintln(os.Stderr, "usage: vinaire-audit-verify <file>... (oldest first; AUDIT_CHAIN_KEY for a keyed chain)")
		os.Exit(2)
	}
	res := audit.VerifyFiles(files, []byte(os.Getenv("AUDIT_CHAIN_KEY")))
	out, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(out))
	if !res.Valid {
		os.Exit(1)
	}
}
