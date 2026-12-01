package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// WriteOutputs writes runs.jsonl and report.md into dir.
func WriteOutputs(dir string, tasks []Task, modes []string, results []RunResult) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.Create(filepath.Join(dir, "runs.jsonl"))
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	for _, r := range results {
		if err := enc.Encode(r); err != nil {
			f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "report.md"), []byte(Report(tasks, modes, results)), 0o644)
}

// Report renders per-task side-by-side results and per-mode summaries as Markdown.
func Report(tasks []Task, modes []string, results []RunResult) string {
	by := map[string]RunResult{}
	for _, r := range results {
		by[r.Task+"\x00"+r.Mode] = r
	}
	var b strings.Builder
	b.WriteString("# Replay report\n\n## Per task\n\n")
	b.WriteString("| task | kind |")
	sep := "|---|---|"
	for _, m := range modes {
		fmt.Fprintf(&b, " %s |", m)
		sep += "---|"
	}
	b.WriteString("\n" + sep + "\n")
	for _, t := range tasks {
		fmt.Fprintf(&b, "| %s | %s |", t.ID, t.Kind)
		for _, m := range modes {
			r, ok := by[t.ID+"\x00"+m]
			if !ok {
				b.WriteString(" - |")
				continue
			}
			fmt.Fprintf(&b, " %s |", cell(r))
		}
		b.WriteString("\n")
	}
	b.WriteString("\n## Failures\n\n")
	nf := 0
	for _, r := range results {
		if r.Pass {
			continue
		}
		nf++
		fmt.Fprintf(&b, "- %s / %s: %s\n", r.Task, r.Mode, strings.Join(append(r.FailedChecks, errList(r.Error)...), "; "))
	}
	if nf == 0 {
		b.WriteString("none\n")
	}
	b.WriteString("\n## Summary per mode\n\n| mode | runs | pass rate | tool calls median | tool calls total | result bytes | tokens (in/out/cache read/cache create) | cost USD | duration s total | purity violations |\n|---|---|---|---|---|---|---|---|---|---|\n")
	for _, m := range modes {
		var rs []RunResult
		for _, r := range results {
			if r.Mode == m {
				rs = append(rs, r)
			}
		}
		b.WriteString(summaryRow(m, rs))
	}
	return b.String()
}

func errList(e string) []string {
	if e == "" {
		return nil
	}
	return []string{"error: " + e}
}

func cell(r RunResult) string {
	status := "PASS"
	if !r.Pass {
		status = "FAIL"
	}
	if len(r.PurityViolations) > 0 {
		status += fmt.Sprintf(" (purity x%d)", len(r.PurityViolations))
	}
	return fmt.Sprintf("%s, %d calls, %d B, $%.4f, %ds", status, r.ToolCalls, r.ResultBytes, r.CostUSD, r.WallMS/1000)
}

func summaryRow(mode string, rs []RunResult) string {
	if len(rs) == 0 {
		return fmt.Sprintf("| %s | 0 | - | - | - | - | - | - | - |\n", mode)
	}
	var pure int // runs with at least one purity violation
	var pass, calls, bytes, in, out, cr, cc int
	var cost float64
	var wall int64
	var cs []int
	for _, r := range rs {
		if r.Pass {
			pass++
		}
		if len(r.PurityViolations) > 0 {
			pure++
		}
		calls += r.ToolCalls
		cs = append(cs, r.ToolCalls)
		bytes += r.ResultBytes
		in += r.Tokens.Input
		out += r.Tokens.Output
		cr += r.Tokens.CacheRead
		cc += r.Tokens.CacheCreation
		cost += r.CostUSD
		wall += r.WallMS
	}
	return fmt.Sprintf("| %s | %d | %d/%d (%.0f%%) | %.1f | %d | %d | %d/%d/%d/%d | %.4f | %d | %d |\n",
		mode, len(rs), pass, len(rs), 100*float64(pass)/float64(len(rs)), median(cs), calls, bytes, in, out, cr, cc, cost, wall/1000, pure)
}

func median(xs []int) float64 {
	s := append([]int(nil), xs...)
	sort.Ints(s)
	n := len(s)
	if n%2 == 1 {
		return float64(s[n/2])
	}
	return float64(s[n/2-1]+s[n/2]) / 2
}
