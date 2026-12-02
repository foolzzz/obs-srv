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
	Description string `json:"description,omitempty"` // what belongs in the vault, from the config; agents choose where to write by it
}

// WhoamiResponse describes the authenticated key.
type WhoamiResponse struct {
	User    string       `json:"user"`
	Key     string       `json:"key"`
	Vaults  []VaultGrant `json:"vaults"` // every vault bound to the key, by name
	Expires *time.Time   `json:"expires,omitempty"`
}
