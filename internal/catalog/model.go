package catalog

import (
	"errors"
	"fmt"
	"time"
)

// WritePolicy controls writes into a space.
type WritePolicy string

// Write policies.
const (
	WriteAllow      WritePolicy = "allow"      // anyone may write
	WriteFlag       WritePolicy = "flag"       // the request must carry Space.Flag
	WriteRegistered WritePolicy = "registered" // only under one of Space.Registered
	WriteDeny       WritePolicy = "deny"
)

// Vault is one independent vault: its own directory, git repository and
// index. A vault without spaces is one area: writable, in git, searched and
// trusted.
type Vault struct {
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Dir         string    `json:"dir"`
	Spaces      []Space   `json:"spaces"` // sorted by name
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Space is a partition of a vault by path prefix, with its own rules.
type Space struct {
	Name           string      `json:"name"`
	Prefix         string      `json:"prefix"` // ends in "/"; "" is the fallback for paths outside every prefix
	Write          WritePolicy `json:"write"`
	Flag           string      `json:"flag,omitempty"`       // for WriteFlag
	Registered     []string    `json:"registered,omitempty"` // for WriteRegistered; each ends in "/"
	Git            bool        `json:"git"`
	SearchDefault  bool        `json:"search_default"`
	Untrusted      bool        `json:"untrusted"`
	Description    string      `json:"description"`
	CommitPrefix   string      `json:"commit_prefix,omitempty"`   // "" = "<name>:"
	RequiredFields []string    `json:"required_fields,omitempty"` // lint: frontmatter every note must have
	StaleDays      int         `json:"stale_days,omitempty"`      // lint: imported_at older than this is stale
}

// User owns API keys; its name is the git author of what its keys write.
type User struct {
	Name      string    `json:"name"`
	Disabled  bool      `json:"disabled"`
	Keys      int       `json:"keys"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// APIKey is one key of a user. Only its SHA-256 is stored.
type APIKey struct {
	User   string   `json:"user"`
	Name   string   `json:"name"`
	SHA256 string   `json:"sha256"`
	Vaults []string `json:"vaults"` // sorted
	// WriteSpaces limits the spaces the key may write, per vault: vault name ->
	// sorted space names. A vault absent from the map is unrestricted; an empty
	// (non-nil) list makes the key read-only there.
	WriteSpaces  map[string][]string `json:"write_spaces,omitempty"`
	ExpiresAt    *time.Time          `json:"expires_at,omitempty"`
	UserDisabled bool                `json:"user_disabled"`
	CreatedAt    time.Time           `json:"created_at"`
}

// AdminKey authenticates on the admin listener only.
type AdminKey struct {
	Name      string    `json:"name"`
	SHA256    string    `json:"sha256"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}

// AdminAccount is an admin login with a bcrypt password hash.
type AdminAccount struct {
	Name               string    `json:"name"`
	PasswordBcrypt     string    `json:"password_bcrypt"`
	MustChangePassword bool      `json:"must_change_password"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// Actor is who made a change and from where.
type Actor struct {
	Name   string // admin key or account name; LocalActor for local commands
	Source string // remote address; LocalActor for local commands
}

// Actors of changes that do not come through the admin interface.
const (
	LocalActor = "local"
	SeedActor  = "seed"
)

// Local is the actor of the local obs-srv commands.
var Local = Actor{Name: LocalActor, Source: LocalActor}

// AuditEntry is one row of the audit log. Detail is a JSON object; it never
// holds a key, a hash or a password.
type AuditEntry struct {
	ID     int64     `json:"id"`
	Time   time.Time `json:"time"`
	Actor  string    `json:"actor"`
	Op     string    `json:"op"`
	Target string    `json:"target"`
	Source string    `json:"source"`
	Detail string    `json:"detail"`
}

// Kind classifies a refused operation.
type Kind string

// Kinds of *Error.
const (
	Invalid  Kind = "invalid"   // the request breaks a rule
	NotFound Kind = "not_found" // a named object does not exist
	Conflict Kind = "conflict"  // the object exists already or is still in use
)

// Error is a refused operation. Nothing was changed.
type Error struct {
	Kind Kind
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

func errf(k Kind, format string, args ...any) *Error {
	return &Error{Kind: k, Msg: fmt.Sprintf(format, args...)}
}

// KindOf returns the Kind of err, or "" when err is not an *Error.
func KindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return ""
}

// ApplyError means the running server could not prepare a committed or
// proposed snapshot (a vault directory that cannot be created, an index that
// cannot be built). For a Change nothing was committed.
type ApplyError struct{ Err error }

func (e *ApplyError) Error() string { return "the server could not apply the change: " + e.Err.Error() }
func (e *ApplyError) Unwrap() error { return e.Err }
