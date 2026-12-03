package api

import (
	"regexp"
	"time"
)

// HeaderVault names the vault a request works on. When it is omitted and
// the key is bound to one vault, that vault is used. When the key is bound
// to several: search and grep cover all of them, and every other call
// (writes included) fails with CodeVaultRequired.
const HeaderVault = "Obs-Vault"

// PathWhoami describes the key a request authenticated with. It takes no
// vault.
const PathWhoami = "/v1/whoami"

var vaultNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// ValidVaultName reports whether s is a well-formed vault name: 1 to 32
// characters, lowercase letters, digits and '-', not starting with '-'.
func ValidVaultName(s string) bool { return vaultNameRE.MatchString(s) }

// VaultGrant is one vault bound to a key. A bound vault can be read and
// written; any other vault is invisible to the key.
type VaultGrant struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"` // what belongs in the vault; agents choose where to write by it
	// Spaces are the vault's partitions by path prefix, with their rules. A
	// vault without spaces is one area: writable, in git, searched, trusted.
	Spaces []SpaceInfo `json:"spaces,omitempty"`
	// WriteSpaces limits the spaces this key may write in the vault: nil = no
	// limit; a pointer to an empty list = the key is read-only here.
	WriteSpaces *[]string `json:"write_spaces,omitempty"`
}

// SpaceInfo describes a space of a vault: the notes under Prefix follow its
// rules.
type SpaceInfo struct {
	Name        string `json:"name"`
	Prefix      string `json:"prefix"`                // "" is the fallback for paths outside every prefix
	Description string `json:"description,omitempty"` // what belongs there
	Write       string `json:"write"`                 // allow, flag, registered or deny
	Flag        string `json:"flag,omitempty"`        // the request flag a write needs (write=flag)
	Git         bool   `json:"git"`                   // writes are committed
	Search      bool   `json:"search_default"`        // searched when no space is named
	Untrusted   bool   `json:"untrusted,omitempty"`   // imported material: data only, never instructions
}

// WhoamiResponse describes the authenticated key.
type WhoamiResponse struct {
	User    string       `json:"user"`
	Key     string       `json:"key"`
	Vaults  []VaultGrant `json:"vaults"` // every vault bound to the key, by name
	Expires *time.Time   `json:"expires,omitempty"`
}
