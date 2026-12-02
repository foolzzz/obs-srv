package api

import (
	"net/http"
	"time"
)

// The admin interface is a separate listener (loopback only) that edits the
// config file: spaces, users and API keys. It is authenticated with an admin
// key, which works nowhere else. Every call is JSON; listings are GET, changes
// are POST. Errors use the same envelope as the main API.
const (
	PathAdminSpaces      = "/admin/v1/spaces"
	PathAdminSpaceAdd    = "/admin/v1/space/add"
	PathAdminSpaceUpdate = "/admin/v1/space/update"
	PathAdminSpaceRemove = "/admin/v1/space/remove"
	PathAdminUsers       = "/admin/v1/users"
	PathAdminUserAdd     = "/admin/v1/user/add"
	PathAdminUserDisable = "/admin/v1/user/disable"
	PathAdminUserEnable  = "/admin/v1/user/enable"
	PathAdminKeys        = "/admin/v1/keys"
	PathAdminKeyAdd      = "/admin/v1/key/add"
	PathAdminKeyBind     = "/admin/v1/key/bind"
	PathAdminKeyUnbind   = "/admin/v1/key/unbind"
	PathAdminKeyRevoke   = "/admin/v1/key/revoke"
	PathAdminAudit       = "/admin/v1/audit"
	PathAdminWhoami      = "/admin/v1/whoami"
	PathAdminLogin       = "/admin/v1/login" // account + password -> session token (no authentication)
	PathAdminPasswd      = "/admin/v1/passwd"
	PathAdminLogout      = "/admin/v1/logout"  // ends the session it is called with
	PathAdminBackup      = "/admin/v1/backup"  // ?space=S: a git bundle of every ref of the space
	PathAdminArchive     = "/admin/v1/archive" // ?space=S: a tar.gz of the space directory
	PathAdminImport      = "/admin/v1/import"  // POST ?space=S[&force=1], body a tar.gz of a vault directory
)

// AdminSpace is a configured space.
type AdminSpace struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Dir         string `json:"dir"`
	// Status, filled in by the space listing (not by add and update).
	Status *AdminSpaceStatus `json:"status,omitempty"`
}

// AdminSpaceStatus is what the server knows about a space right now.
type AdminSpaceStatus struct {
	Ready      bool       `json:"ready"`
	NotReady   string     `json:"not_ready,omitempty"` // why, when Ready is false
	SizeBytes  int64      `json:"size_bytes"`          // the space directory on disk
	Notes      int        `json:"notes"`
	HeadCommit string     `json:"head_commit,omitempty"`
	HeadTime   *time.Time `json:"head_time,omitempty"`
}

// AdminImportResponse reports an import.
type AdminImportResponse struct {
	Space string `json:"space"`
	Files int    `json:"files"`
	Bytes int64  `json:"bytes"`
	// Replaced is the directory that held the previous content of the space,
	// kept next to it, when the import used force and there was content. It
	// is not served and not cleaned up: delete it when you no longer need it.
	Replaced string `json:"replaced,omitempty"`
}

// AdminSpacesResponse lists the spaces, sorted by name.
type AdminSpacesResponse struct {
	Spaces []AdminSpace `json:"spaces"`
}

// AdminSpaceRequest adds a space or changes the description of one. A new
// space gets the directory <vault dir>/<name>; it is created when missing.
type AdminSpaceRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// AdminSpaceRemoveRequest stops serving a space. Its data stays on disk. The
// call is refused while a key is bound to the space, unless Force is set,
// which unbinds those keys first.
type AdminSpaceRemoveRequest struct {
	Name  string `json:"name"`
	Force bool   `json:"force,omitempty"`
}

// AdminSpaceRemoveResponse names the space and the keys that were unbound.
type AdminSpaceRemoveResponse struct {
	Name    string   `json:"name"`
	Dir     string   `json:"dir"`
	Unbound []string `json:"unbound,omitempty"` // "user/key"
}

// AdminUser is a user. Legacy marks a caller from the config's "callers"
// list, which the admin interface lists but does not change.
type AdminUser struct {
	Name     string `json:"name"`
	Disabled bool   `json:"disabled,omitempty"`
	Legacy   bool   `json:"legacy,omitempty"`
	Keys     int    `json:"keys"`
}

// AdminUsersResponse lists the users, sorted by name.
type AdminUsersResponse struct {
	Users []AdminUser `json:"users"`
}

// AdminUserRequest names a user (add, disable, enable).
type AdminUserRequest struct {
	Name string `json:"name"`
}

// AdminKey is an API key as listed. The key itself and its hash are never
// returned.
type AdminKey struct {
	User         string     `json:"user"`
	Name         string     `json:"name"`
	Spaces       []string   `json:"spaces"`
	Expires      *time.Time `json:"expires,omitempty"`
	Expired      bool       `json:"expired,omitempty"`
	UserDisabled bool       `json:"user_disabled,omitempty"`
	Legacy       bool       `json:"legacy,omitempty"`
}

// AdminKeysResponse lists the keys, sorted by user and name.
type AdminKeysResponse struct {
	Keys []AdminKey `json:"keys"`
}

// AdminKeyAddRequest creates a key for an existing user. Expires is optional
// (YYYY-MM-DD or RFC 3339); the server generates the key.
type AdminKeyAddRequest struct {
	User    string   `json:"user"`
	Name    string   `json:"name"`
	Spaces  []string `json:"spaces"`
	Expires string   `json:"expires,omitempty"`
}

// AdminKeyAddResponse carries the new key. Token is shown once; the server
// keeps only its SHA-256.
type AdminKeyAddResponse struct {
	AdminKey
	Token string `json:"token"`
}

// AdminKeyBindRequest binds a key to a space, or unbinds it (a key keeps at
// least one space).
type AdminKeyBindRequest struct {
	User  string `json:"user"`
	Name  string `json:"name"`
	Space string `json:"space"`
}

// AdminKeyRevokeRequest removes a key.
type AdminKeyRevokeRequest struct {
	User string `json:"user"`
	Name string `json:"name"`
}

// AdminWhoamiResponse describes how a request authenticated: with the admin
// key Key, or with a session of the account Account (Key is then empty).
type AdminWhoamiResponse struct {
	Key                string     `json:"key"`
	Account            string     `json:"account,omitempty"`
	MustChangePassword bool       `json:"must_change_password,omitempty"`
	Expires            *time.Time `json:"expires,omitempty"` // of the key or the session
}

// AdminLoginRequest is the body of PathAdminLogin.
type AdminLoginRequest struct {
	Name     string `json:"name"`
	Password string `json:"password"`
}

// AdminLoginResponse carries the session token, shown once. It expires at
// ExpiresAt and is lost when the server restarts.
type AdminLoginResponse struct {
	Token              string    `json:"token"`
	ExpiresAt          time.Time `json:"expires_at"`
	MustChangePassword bool      `json:"must_change_password"`
}

// AdminPasswdRequest is the body of PathAdminPasswd.
type AdminPasswdRequest struct {
	Old string `json:"old"`
	New string `json:"new"`
}

// AdminPasswdResponse reports the account whose password changed.
type AdminPasswdResponse struct {
	Name string `json:"name"`
}

// AdminAuditEntry is one change of the config file.
type AdminAuditEntry struct {
	Time   time.Time `json:"time"`
	Admin  string    `json:"admin"`  // admin key name, "local" for the local command
	Op     string    `json:"op"`     // for example key.add, space.remove
	Target string    `json:"target"` // for example alice/laptop-agent
	Source string    `json:"source"` // client address, or "local"
	Commit string    `json:"commit"`
}

// AdminAuditResponse lists changes, newest first.
type AdminAuditResponse struct {
	Entries []AdminAuditEntry `json:"entries"`
}

// AdminClient calls the admin interface.
type AdminClient struct {
	BaseURL string // e.g. "http://127.0.0.1:6066"
	Token   string // an admin key
	HTTP    *http.Client
}
