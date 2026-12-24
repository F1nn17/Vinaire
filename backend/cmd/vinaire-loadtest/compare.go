package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// compare judges "head is not worse than base by more than N %" (Roadmap Phase 140). Each side is several -json
// reports of the same scenario, taken alternately on the same machine; the medians are compared, so one slow run
// on a shared runner does not decide. An absolute baseline from another day or machine would measure the runner.
//
//	vinaire-loadtest compare -base b1.json,b2.json,b3.json -head h1.json,h2.json,h3.json -tolerance 20
func runCompare(args []string, out io.Writer) int {
	fs := flag.NewFlagSet("compare", flag.ContinueOnError)
	fs.SetOutput(out)
	base := fs.String("base", "", "reports of the baseline, comma-separated")
	head := fs.String("head", "", "reports of the code under test, comma-separated")
	tolerance := fs.Float64("tolerance", 20, "how many percent worse is still accepted")
	floor := fs.Float64("floor-ms", 50, "a latency difference below this many milliseconds is noise, whatever its percentage")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	b, err := readReports(*base)
	if err == nil {
		var h []report
		if h, err = readReports(*head); err == nil {
			return judge(b, h, *tolerance, *floor, out)
		}
	}
	fmt.Fprintln(out, err)
	return 2
}

func readReports(list string) ([]report, error) {
	var out []report
	for _, f := range strings.Split(list, ",") {
		if f == "" {
			continue
		}
		raw, err := os.ReadFile(f) // #nosec G304 -- the operator of the load test names the file
		if err != nil {
			return nil, err
		}
		var r report
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		if r.Requests == 0 {
			return nil, fmt.Errorf("%s: no requests, nothing to compare", f)
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("-base and -head each need at least one report")
	}
	return out, nil
}

func median(rs []report, f func(report) float64) float64 {
	v := make([]float64, len(rs))
	for i, r := range rs {
		v[i] = f(r)
	}
	sort.Float64s(v)
	if n := len(v); n%2 == 0 {
		return (v[n/2-1] + v[n/2]) / 2
	}
	return v[len(v)/2]
}

func judge(base, head []report, tolerance, floor float64, out io.Writer) int {
	metrics := []struct {
		name   string
		higher bool // higher is better
		floor  float64
		value  func(report) float64
	}{
		{"p50 ms", false, floor, func(r report) float64 { return r.P50 }},
		{"p95 ms", false, floor, func(r report) float64 { return r.P95 }},
		{"requests/s", true, 0, func(r report) float64 { return r.RPS }},
		{"failed requests %", false, 0.5, func(r report) float64 { return 100 * float64(r.Errors+r.Non2xx) / float64(r.Requests) }},
	}
	code := 0
	for _, m := range metrics {
		b, h := median(base, m.value), median(head, m.value)
		worse := h - b
		if m.higher {
			worse = b - h
		}
		verdict := "ok"
		if worse > b*tolerance/100 && worse > m.floor {
			verdict, code = "REGRESSION", 1
		}
		fmt.Fprintf(out, "%-18s base %10.1f  head %10.1f  %s\n", m.name, b, h, verdict)
	}
	return code
}
