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

// InvalidError means an edit produced a configuration that fails validation.
// The file was not touched.
type InvalidError struct{ Err error }

func (e *InvalidError) Error() string { return e.Err.Error() }
func (e *InvalidError) Unwrap() error { return e.Err }

// Change is the result of an edit: the file content before it and the
// validated configuration written.
type Change struct {
	Prev []byte
	Next *Config
}

var editMu sync.Mutex

// Edit reads the config file, lets fn change the Doc, validates the whole
// result (the same rules as Load and a hot reload) and writes it back
// atomically (temp file in the same directory, then rename). It returns the
// validated new Config. If fn or validation fails, the file is not touched;
// a validation failure is an *InvalidError.
//
// Only the callers, users and spaces entries are rewritten (their comments are
// lost); all other keys and comments, the admin keys included, are preserved
// as written. The running server picks the change up on its next poll, or at
// once via app.Control.Reload. Edit does not apply Dir/Zones changes of
// existing spaces; the server only logs those until restart.
func (c *Config) Edit(fn func(*Doc) error) (*Config, error) {
	ch, err := c.EditChange(fn)
	if err != nil {
		return nil, err
	}
	return ch.Next, nil
}

// EditChange is Edit that also returns the previous file content, so a caller
// whose follow-up step fails can put it back with Restore.
func (c *Config) EditChange(fn func(*Doc) error) (Change, error) {
	return c.edit(func(raw []byte) ([]byte, error) {
		var doc Doc
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("parse config %s: %w", c.ConfigFile, err)
		}
		if err := fn(&doc); err != nil {
			return nil, err
		}
		return replaceSections(raw, []section{
			{"callers", doc.Callers, len(doc.Callers) > 0},
			{"users", doc.Users, len(doc.Users) > 0},
			{"spaces", doc.Spaces, len(doc.Spaces) > 0},
		})
	})
}

// EditAdmins is Edit for the admin keys, which only the local admin-key
// command changes. Nothing else in the file is rewritten.
func (c *Config) EditAdmins(fn func(*[]Admin) error) (Change, error) {
	return c.edit(func(raw []byte) ([]byte, error) {
		var doc struct {
			Admins []Admin `yaml:"admins"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("parse config %s: %w", c.ConfigFile, err)
		}
		if err := fn(&doc.Admins); err != nil {
			return nil, err
		}
		return replaceSections(raw, []section{{"admins", doc.Admins, len(doc.Admins) > 0}})
	})
}

func (c *Config) edit(mutate func(raw []byte) ([]byte, error)) (Change, error) {
	editMu.Lock()
	defer editMu.Unlock()
	unlock, err := lockFile(c.ConfigFile + ".lock")
	if err != nil {
		return Change{}, fmt.Errorf("lock config: %w", err)
	}
	defer unlock()
	raw, err := os.ReadFile(c.ConfigFile)
	if err != nil {
		return Change{}, fmt.Errorf("read config %s: %w", c.ConfigFile, err)
	}
	out, err := mutate(raw)
	if err != nil {
		return Change{}, err
	}
	next, err := c.Parse(out)
	if err != nil {
		return Change{}, &InvalidError{Err: err}
	}
	if err := writeAtomic(c.ConfigFile, out); err != nil {
		return Change{}, err
	}
	return Change{Prev: raw, Next: next}, nil
}

// Restore writes prev (from Change.Prev) back as the config file.
func (c *Config) Restore(prev []byte) error {
	editMu.Lock()
	defer editMu.Unlock()
	unlock, err := lockFile(c.ConfigFile + ".lock")
	if err != nil {
		return fmt.Errorf("lock config: %w", err)
	}
	defer unlock()
	return writeAtomic(c.ConfigFile, prev)
}

// section is one top-level key of the config file that is rewritten.
type section struct {
	key string
	val any
	set bool // false removes the key
}

// replaceSections re-encodes raw with the given top-level keys replaced.
func replaceSections(raw []byte, sections []section) ([]byte, error) {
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
