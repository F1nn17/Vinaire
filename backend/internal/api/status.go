package api

import "fmt"

// formatReady renders a "ready/desired" pair the same way every workload
// list row already does (e.g. WorkloadRow.Ready), for reuse on detail pages.
func formatReady(ready, desired int32) string {
	return fmt.Sprintf("%d/%d", ready, desired)
}
