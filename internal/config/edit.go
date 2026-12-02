package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"gopkg.in/yaml.v3"
)

// Doc is the part of the config file that the admin interface edits: who may
// do what. Every other setting in the file is left exactly as written.
type Doc struct {
	Callers []Caller `yaml:"callers,omitempty"`
	Users   []User   `yaml:"users,omitempty"`
	Spaces  []Space  `yaml:"spaces,omitempty"`
}

var editMu sync.Mutex

// Edit reads the config file, lets fn change the Doc, validates the whole
// result (the same rules as Load and a hot reload) and writes it back
// atomically (temp file in the same directory, then rename). It returns the
// validated new Config. If fn or validation fails, the file is not touched.
//
// Only the callers, users and spaces entries are rewritten (their comments are
// lost); all other keys and comments are preserved. The running server picks
// the change up on its next poll, or at once via app.Control.Reload.
// Edit does not apply Dir/Zones changes of existing spaces; the server only
// logs those until restart.
func (c *Config) Edit(fn func(*Doc) error) (*Config, error) {
	editMu.Lock()
	defer editMu.Unlock()
	raw, err := os.ReadFile(c.ConfigFile)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", c.ConfigFile, err)
	}
	var doc Doc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", c.ConfigFile, err)
	}
	if err := fn(&doc); err != nil {
		return nil, err
	}
	out, err := replaceDoc(raw, doc)
	if err != nil {
		return nil, err
	}
	next, err := c.Parse(out)
	if err != nil {
		return nil, err
	}
	if err := writeAtomic(c.ConfigFile, out); err != nil {
		return nil, err
	}
	return next, nil
}

// replaceDoc re-encodes raw with the three identity sections replaced.
func replaceDoc(raw []byte, doc Doc) ([]byte, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if root.Kind == 0 {
		root = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode}}}
	}
	m := root.Content[0]
	if m.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("config: top level is not a mapping")
	}
	sections := []struct {
		key string
		val any
		set bool
	}{
		{"callers", doc.Callers, len(doc.Callers) > 0},
		{"users", doc.Users, len(doc.Users) > 0},
		{"spaces", doc.Spaces, len(doc.Spaces) > 0},
	}
	for _, s := range sections {
		idx := -1
		for i := 0; i+1 < len(m.Content); i += 2 {
			if m.Content[i].Value == s.key {
				idx = i
				break
			}
		}
		switch {
		case !s.set && idx >= 0:
			m.Content = append(m.Content[:idx], m.Content[idx+2:]...)
		case s.set:
			var v yaml.Node
			if err := v.Encode(s.val); err != nil {
				return nil, fmt.Errorf("encode %s: %w", s.key, err)
			}
			if idx >= 0 {
				m.Content[idx+1] = &v
			} else {
				m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s.key}, &v)
			}
		}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&root); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeAtomic replaces path with data via a temp file and rename, keeping the
// file's mode.
func writeAtomic(path string, data []byte) error {
	mode := os.FileMode(0o600)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write config: %w", err)
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return fmt.Errorf("write config: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("write config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	return nil
}
