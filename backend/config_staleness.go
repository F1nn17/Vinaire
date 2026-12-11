package main

import (
	"fmt"
	"strings"
	"time"
)

// parseConfigMaxStaleness reads CONFIG_MAX_STALENESS (Roadmap VAI-07): empty or "0" is off (the default); otherwise a Go
// duration of at least three sync intervals and at most one hour. Unlike CONFIG_SYNC_INTERVAL a bad value is an error —
// a limit that silently turned itself off would be the opposite of what was asked.
func parseConfigMaxStaleness(raw string, syncInterval time.Duration) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "0" {
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("CONFIG_MAX_STALENESS=%q is not a duration (write it like 2m)", raw)
	}
	if d < 3*syncInterval {
		return 0, fmt.Errorf("CONFIG_MAX_STALENESS=%q is shorter than three sync intervals (%s): a single slow read would take the replica out", raw, 3*syncInterval)
	}
	if d > time.Hour {
		return 0, fmt.Errorf("CONFIG_MAX_STALENESS=%q is longer than 1h", raw)
	}
	return d, nil
}
