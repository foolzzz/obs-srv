package main

import (
	"fmt"
	"strings"
)

const (
	diffContext   = 2
	diffMaxCells  = 4_000_000 // limit for the LCS table of the changed middle
	diffMaxOutput = 40        // lines of diff kept in a report
)

type diffOp struct {
	kind byte // ' ', '-' or '+'
	text string
}

// lineOps returns an edit script from a to b: common prefix and suffix are
// trimmed first, the middle uses a longest-common-subsequence table. A middle
// too large for the table is reported as one replaced block.
func lineOps(a, b []string) []diffOp {
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	ma, mb := a[pre:len(a)-suf], b[pre:len(b)-suf]
	var ops []diffOp
	for _, l := range a[:pre] {
		ops = append(ops, diffOp{' ', l})
	}
	if len(ma)*len(mb) > diffMaxCells {
		for _, l := range ma {
			ops = append(ops, diffOp{'-', l})
		}
		for _, l := range mb {
			ops = append(ops, diffOp{'+', l})
		}
	} else {
		ops = append(ops, lcsOps(ma, mb)...)
	}
	for _, l := range a[len(a)-suf:] {
		ops = append(ops, diffOp{' ', l})
	}
	return ops
}

func lcsOps(a, b []string) []diffOp {
	// t[i][j] is the LCS length of a[i:] and b[j:].
	t := make([][]int32, len(a)+1)
	for i := range t {
		t[i] = make([]int32, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				t[i][j] = t[i+1][j+1] + 1
			} else {
				t[i][j] = max(t[i+1][j], t[i][j+1])
			}
		}
	}
	var ops []diffOp
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			ops = append(ops, diffOp{' ', a[i]})
			i++
			j++
		case t[i+1][j] >= t[i][j+1]:
			ops = append(ops, diffOp{'-', a[i]})
			i++
		default:
			ops = append(ops, diffOp{'+', b[j]})
			j++
		}
	}
	for ; i < len(a); i++ {
		ops = append(ops, diffOp{'-', a[i]})
	}
	for ; j < len(b); j++ {
		ops = append(ops, diffOp{'+', b[j]})
	}
	return ops
}

// unifiedDiff renders a short unified diff of two texts, "" when equal. The
// output is cut after diffMaxOutput lines.
func unifiedDiff(fromName, toName, from, to string) string {
	if from == to {
		return ""
	}
	ops := lineOps(strings.Split(from, "\n"), strings.Split(to, "\n"))
	var out []string
	out = append(out, "--- "+fromName, "+++ "+toName)

	// Mark the ops kept in a hunk: changes and diffContext lines around them.
	keep := make([]bool, len(ops))
	for i, op := range ops {
		if op.kind == ' ' {
			continue
		}
		for k := max(0, i-diffContext); k <= min(len(ops)-1, i+diffContext); k++ {
			keep[k] = true
		}
	}
	aLine, bLine := 1, 1 // 1-based line numbers of ops[i] in each text
	for i := 0; i < len(ops); {
		if !keep[i] {
			aLine, bLine = advance(aLine, bLine, ops[i].kind)
			i++
			continue
		}
		j, aN, bN := i, 0, 0
		for j < len(ops) && keep[j] {
			if ops[j].kind != '+' {
				aN++
			}
			if ops[j].kind != '-' {
				bN++
			}
			j++
		}
		out = append(out, fmt.Sprintf("@@ -%d,%d +%d,%d @@", aLine, aN, bLine, bN))
		for ; i < j; i++ {
			out = append(out, string(ops[i].kind)+ops[i].text)
			aLine, bLine = advance(aLine, bLine, ops[i].kind)
		}
	}
	if len(out) > diffMaxOutput {
		out = append(out[:diffMaxOutput], "... (diff truncated)")
	}
	return strings.Join(out, "\n")
}

func advance(a, b int, kind byte) (int, int) {
	if kind != '+' {
		a++
	}
	if kind != '-' {
		b++
	}
	return a, b
}
