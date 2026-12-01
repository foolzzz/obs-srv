package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
)

// OpReport is one row of a result table. Latencies are in milliseconds and
// cover successful requests only; Count includes errors and conflicts.
type OpReport struct {
	Name      string  `json:"name"`
	Count     int     `json:"count"`
	Errors    int     `json:"errors"`
	Conflicts int     `json:"conflicts"`
	QPS       float64 `json:"qps"`
	P50       float64 `json:"p50_ms"`
	P90       float64 `json:"p90_ms"`
	P99       float64 `json:"p99_ms"`
	Max       float64 `json:"max_ms"`
}

// PhaseReport is the result of one load phase (read or write).
type PhaseReport struct {
	Concurrency  int        `json:"concurrency"`
	DurationS    float64    `json:"duration_s"`
	OverallQPS   float64    `json:"overall_qps"`
	Ops          []OpReport `json:"ops"`
	ErrorSamples []string   `json:"error_samples,omitempty"`
}

// Report is the full benchmark result.
type Report struct {
	Read  *PhaseReport `json:"read,omitempty"`
	Write *PhaseReport `json:"write,omitempty"`
}

func writeTable(w io.Writer, title string, pr *PhaseReport) {
	fmt.Fprintf(w, "%s (concurrency %d, %.1fs)\n", title, pr.Concurrency, pr.DurationS)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "operation\tcount\terrors\tconflicts\tqps\tp50 ms\tp90 ms\tp99 ms\tmax ms\t")
	for _, o := range pr.Ops {
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%.1f\t%.2f\t%.2f\t%.2f\t%.2f\t\n",
			o.Name, o.Count, o.Errors, o.Conflicts, o.QPS, o.P50, o.P90, o.P99, o.Max)
	}
	tw.Flush()
	fmt.Fprintf(w, "overall qps: %.1f\n", pr.OverallQPS)
	for _, s := range pr.ErrorSamples {
		fmt.Fprintf(w, "error sample: %s\n", strings.ReplaceAll(s, "\n", " "))
	}
}

// Print renders the human-readable tables.
func (r Report) Print(w io.Writer) {
	if r.Read != nil {
		writeTable(w, "read load", r.Read)
	}
	if r.Write != nil {
		if r.Read != nil {
			fmt.Fprintln(w)
		}
		writeTable(w, "write load", r.Write)
	}
}

func writeJSON(path string, r Report) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}
