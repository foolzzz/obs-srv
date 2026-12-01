package main

import (
	"fmt"
	"math/rand"
	"strconv"
	"strings"
)

// Read operation names, in report order.
var readOps = []string{"search", "read", "backlinks", "grep", "tasks", "outline"}

const defaultMix = "search=40,read=30,backlinks=10,grep=10,tasks=5,outline=5"

// picker chooses an operation by weight.
type picker struct {
	names []string
	cum   []int
	total int
}

// parseMix parses "name=weight,..." into a picker. Unknown names, duplicate
// names, negative or non-numeric weights and an all-zero mix are rejected.
func parseMix(s string) (*picker, error) {
	valid := map[string]bool{}
	for _, n := range readOps {
		valid[n] = true
	}
	seen := map[string]bool{}
	p := &picker{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, w, ok := strings.Cut(part, "=")
		name = strings.TrimSpace(name)
		if !ok {
			return nil, fmt.Errorf("mix entry %q: want name=weight", part)
		}
		if !valid[name] {
			return nil, fmt.Errorf("mix entry %q: unknown operation (want one of %s)", part, strings.Join(readOps, ", "))
		}
		if seen[name] {
			return nil, fmt.Errorf("mix entry %q: duplicate operation", name)
		}
		seen[name] = true
		weight, err := strconv.Atoi(strings.TrimSpace(w))
		if err != nil || weight < 0 {
			return nil, fmt.Errorf("mix entry %q: weight must be a non-negative integer", part)
		}
		if weight == 0 {
			continue
		}
		p.total += weight
		p.names = append(p.names, name)
		p.cum = append(p.cum, p.total)
	}
	if p.total == 0 {
		return nil, fmt.Errorf("mix %q has no operation with a positive weight", s)
	}
	return p, nil
}

func (p *picker) pick(r *rand.Rand) string {
	x := r.Intn(p.total)
	for i, c := range p.cum {
		if x < c {
			return p.names[i]
		}
	}
	return p.names[len(p.names)-1]
}
