package main

import (
	"fmt"
	"strings"
	"time"
)

// parseConfigMaxStaleness reads CONFIG_MAX_STALENESS (Roadmap VAI-07): empty or "0" is off (the default of the program); "auto" is
// max(2m, 4 sync intervals); otherwise a Go
// duration of at least three sync intervals and at most one hour. Unlike CONFIG_SYNC_INTERVAL a bad value is an error —
// a limit that silently turned itself off would be the opposite of what was asked.
func parseConfigMaxStaleness(raw string, syncInterval time.Duration) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "0" {
		return 0, nil
	}
	if raw == "auto" {
		// what the chart sets with more than one replica when nothing is configured (Roadmap Phase 118): two minutes, or four sync
		// intervals if that is longer, never over the hour
		return min(max(2*time.Minute, 4*syncInterval), time.Hour), nil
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
