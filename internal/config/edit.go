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
	Vaults  []Vault  `yaml:"vaults,omitempty"`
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
// Only the callers, users and vaults entries are rewritten (their comments are
// lost); all other keys and comments, the admin keys included, are preserved
// as written. The running server picks the change up on its next poll, or at
// once via app.Control.Reload. Edit does not apply Dir/Spaces changes of
// existing vaults; the server only logs those until restart.
func (c *Config) Edit(fn func(*Doc) error) (*Config, error) {
	ch, err := c.EditChange(fn)
	if err != nil {
		return nil, err
	}
	return ch.Next, nil
}

// EditChange is Edit that also returns the previous file content.
func (c *Config) EditChange(fn func(*Doc) error) (Change, error) {
	return c.Transact(fn, Steps{})
}

// EditAdmins is Edit for the admin keys, which only the local admin-key
// command changes. Nothing else in the file is rewritten.
func (c *Config) EditAdmins(fn func(*[]Admin) error) (Change, error) {
	return c.TransactAdmins(fn, Steps{})
}

// Steps are the follow-ups of a change that must happen under the same lock
// as the edit, so that no other writer (this process or another one, such as
// the local admin-key command) can slip in between. Each may be nil.
type Steps struct {
	// Ensure runs first, before the file is read (for example: commit a
	// snapshot of hand edits to the history).
	Ensure func() error
	// Apply makes the new file live (a reload). If it fails, the change is
	// rolled back and Apply runs once more to go back to the old file.
	Apply func() error
	// Record writes the history entry. If it fails, the change is rolled back.
	Record func() error
}

// ConflictError means a step failed and the change could not be rolled back
// because the file no longer holds what the change wrote: someone outside the
// lock edited it. The file is left as it is.
type ConflictError struct{ Err error }

func (e *ConflictError) Error() string {
	return e.Err.Error() + "; the config file was changed by someone else meanwhile, so it was not restored"
}
func (e *ConflictError) Unwrap() error { return e.Err }

// Transact is EditChange with Steps: edit, apply and record as one
// transaction under editMu and the file lock. A failing Apply or Record
// restores the previous content, but only if the file still holds exactly
// what this transaction wrote (compare and swap); otherwise it reports a
// *ConflictError.
func (c *Config) Transact(fn func(*Doc) error, st Steps) (Change, error) {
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
			{"vaults", doc.Vaults, len(doc.Vaults) > 0},
		})
	}, st)
}

// TransactAdmins is Transact for the admin keys.
func (c *Config) TransactAdmins(fn func(*[]Admin) error, st Steps) (Change, error) {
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
		// An emptied list stays as "admins: []": the key's absence marks a
		// fresh config, which gets the default admin account at startup.
		return replaceSections(raw, []section{{"admins", doc.Admins, len(doc.Admins) > 0 || hasKey(raw, "admins")}})
	}, st)
}

// TransactAdminAccounts is Transact for the admin accounts.
func (c *Config) TransactAdminAccounts(fn func(*[]AdminAccount) error, st Steps) (Change, error) {
	return c.edit(func(raw []byte) ([]byte, error) {
		var doc struct {
			Accounts []AdminAccount `yaml:"admin_accounts"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("parse config %s: %w", c.ConfigFile, err)
		}
		if err := fn(&doc.Accounts); err != nil {
			return nil, err
		}
		return replaceSections(raw, []section{{"admin_accounts", doc.Accounts, len(doc.Accounts) > 0 || hasKey(raw, "admin_accounts")}})
	}, st)
}

// hasKey reports whether the top level of the YAML text has key.
func hasKey(raw []byte, key string) bool {
	var top map[string]any
	_ = yaml.Unmarshal(raw, &top)
	_, ok := top[key]
	return ok
}

func (c *Config) edit(mutate func(raw []byte) ([]byte, error), st Steps) (Change, error) {
	editMu.Lock()
	defer editMu.Unlock()
	// The lock sits next to the real file, whatever name the file is reached by.
	lockPath := c.ConfigFile
	if real, err := filepath.EvalSymlinks(lockPath); err == nil {
		lockPath = real
	}
	unlock, err := lockFile(lockPath + ".lock")
	if err != nil {
		return Change{}, fmt.Errorf("lock config: %w", err)
	}
	defer unlock()
	if st.Ensure != nil {
		if err := st.Ensure(); err != nil {
			return Change{}, err
		}
	}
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
	rollback := func(cause error) error {
		cur, rerr := os.ReadFile(c.ConfigFile)
		if rerr != nil || Hash(cur) != Hash(out) {
			return &ConflictError{Err: cause}
		}
		if werr := writeAtomic(c.ConfigFile, raw); werr != nil {
			return fmt.Errorf("%w; restoring the previous config also failed: %v", cause, werr)
		}
		if st.Apply != nil {
			if aerr := st.Apply(); aerr != nil {
				return fmt.Errorf("%w; reloading the restored config also failed: %v", cause, aerr)
			}
		}
		return cause
	}
	if st.Apply != nil {
		if err := st.Apply(); err != nil {
			return Change{}, rollback(fmt.Errorf("the server could not apply the change: %w", err))
		}
	}
	if st.Record != nil {
		if err := st.Record(); err != nil {
			return Change{}, rollback(err)
		}
	}
	return Change{Prev: raw, Next: next}, nil
}

// WithLock runs fn under the config lock (the process mutex and the file lock),
// the lock every config change and every history commit takes, so a caller
// that touches the config directory's git repository without editing the file
// (an audit record) cannot interleave with one that does.
func (c *Config) WithLock(fn func() error) error {
	editMu.Lock()
	defer editMu.Unlock()
	lockPath := c.ConfigFile
	if real, err := filepath.EvalSymlinks(lockPath); err == nil {
		lockPath = real
	}
	unlock, err := lockFile(lockPath + ".lock")
	if err != nil {
		return fmt.Errorf("lock config: %w", err)
	}
	defer unlock()
	return fn()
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

// writeAtomic replaces path with data via a temp file and rename. The file is
// private (0600): it holds key hashes. A symlinked config file is followed, so
// the link stays a link and its target is replaced.
func writeAtomic(path string, data []byte) error {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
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
	if err := tmp.Chmod(0o600); err != nil {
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
