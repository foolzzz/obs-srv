package api

import (
	"regexp"
	"time"
)

// HeaderSpace names the space a request works on. When it is omitted and
// the key is bound to one space, that space is used. When the key is bound
// to several: search and grep cover all of them, and every other call
// (writes included) fails with CodeSpaceRequired.
const HeaderSpace = "Obs-Space"

// PathWhoami describes the key a request authenticated with. It takes no
// space.
const PathWhoami = "/v1/whoami"

var spaceNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// ValidSpaceName reports whether s is a well-formed space name: 1 to 32
// characters, lowercase letters, digits and '-', not starting with '-'.
func ValidSpaceName(s string) bool { return spaceNameRE.MatchString(s) }

// SpaceGrant is one space bound to a key. A bound space can be read and
// written; any other space is invisible to the key.
type SpaceGrant struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"` // what belongs in the space, from the config; agents choose where to write by it
}

// WhoamiResponse describes the authenticated key.
type WhoamiResponse struct {
	User    string       `json:"user"`
	Key     string       `json:"key"`
	Spaces  []SpaceGrant `json:"spaces"` // every space bound to the key, by name
	Expires *time.Time   `json:"expires,omitempty"`
}
