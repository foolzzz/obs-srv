package main

import (
	"bytes"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// Task is one unit of agent work, run once per mode.
type Task struct {
	ID     string `yaml:"id"`
	Kind   string `yaml:"kind"` // read | write
	Prompt string `yaml:"prompt"`
	Checks Checks `yaml:"checks"`
}

// Checks are the pass criteria of a task; every configured check must hold.
type Checks struct {
	AnswerContains    []string    `yaml:"answer_contains"`
	AnswerContainsAny [][]string  `yaml:"answer_contains_any"`
	AnswerNotContains []string    `yaml:"answer_not_contains"`
	Files             []FileCheck `yaml:"files"`
	MinNewCommits     int         `yaml:"min_new_commits"`
}

// FileCheck inspects one file of the vault copy after the run.
type FileCheck struct {
	Path        string   `yaml:"path"`
	Contains    []string `yaml:"contains"`
	NotContains []string `yaml:"not_contains"`
	Exists      *bool    `yaml:"exists"` // nil = must exist when Contains is set, otherwise unchecked
}

// LoadTasks reads and validates a tasks file.
func LoadTasks(path string) ([]Task, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseTasks(raw)
}

// ParseTasks parses and validates tasks YAML.
func ParseTasks(raw []byte) ([]Task, error) {
	var tasks []Task
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&tasks); err != nil {
		return nil, fmt.Errorf("parse tasks: %w", err)
	}
	seen := map[string]bool{}
	for i, t := range tasks {
		switch {
		case t.ID == "":
			return nil, fmt.Errorf("task #%d: missing id", i+1)
		case seen[t.ID]:
			return nil, fmt.Errorf("task %q: duplicate id", t.ID)
		case t.Kind != "read" && t.Kind != "write":
			return nil, fmt.Errorf("task %q: kind must be read or write, got %q", t.ID, t.Kind)
		case t.Prompt == "":
			return nil, fmt.Errorf("task %q: missing prompt", t.ID)
		case t.Checks.MinNewCommits < 0:
			return nil, fmt.Errorf("task %q: min_new_commits must be >= 0", t.ID)
		}
		for _, f := range t.Checks.Files {
			if f.Path == "" {
				return nil, fmt.Errorf("task %q: file check without path", t.ID)
			}
		}
		seen[t.ID] = true
	}
	return tasks, nil
}

// filterTasks keeps only the tasks named in only (all when empty); unknown ids are an error.
func filterTasks(tasks []Task, only []string) ([]Task, error) {
	if len(only) == 0 {
		return tasks, nil
	}
	byID := map[string]Task{}
	for _, t := range tasks {
		byID[t.ID] = t
	}
	var out []Task
	for _, id := range only {
		t, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("--only: unknown task %q", id)
		}
		out = append(out, t)
	}
	return out, nil
}
