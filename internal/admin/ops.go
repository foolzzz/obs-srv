package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/catalog"
	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/pkg/api"
)

func badf(format string, args ...any) *api.Error {
	return api.Errorf(api.CodeBadRequest, format, args...)
}

// actor is who makes a change through this call.
func (c call) actor() catalog.Actor { return catalog.Actor{Name: c.admin, Source: c.source} }

// catErr turns the error of a catalog operation into the API error. A refused
// operation keeps its message; anything else is logged and is internal.
func (h *handler) catErr(op string, err error) error {
	if err == nil {
		return nil
	}
	var ce *catalog.Error
	if errors.As(err, &ce) {
		switch ce.Kind {
		case catalog.NotFound:
			return api.Errorf(api.CodeNotFound, "%s", ce.Msg)
		case catalog.Conflict:
			return api.Errorf(api.CodeConflict, "%s", ce.Msg)
		default:
			return badf("%s", ce.Msg)
		}
	}
	var ae *api.Error
	if errors.As(err, &ae) {
		return ae
	}
	h.log.Error("admin change failed", "op", op, "err", err.Error())
	return api.Errorf(api.CodeInternal, "%v", err)
}

// current reads the catalog as it is now.
func (h *handler) current(ctx context.Context) (*catalog.Snapshot, error) {
	s, err := h.d.Catalog.Load(ctx)
	if err != nil {
		return nil, api.Errorf(api.CodeInternal, "%v", err)
	}
	return s, nil
}

func checkVaultName(s string) error {
	if !api.ValidVaultName(s) {
		return badf("invalid vault name %q (want lowercase letters, digits and '-', 1 to 32 characters, not starting with '-')", s)
	}
	return nil
}

// ---- vaults ----

func adminSpace(vault string, s catalog.Space) api.AdminSpace {
	return api.AdminSpace{
		Vault: vault, Name: s.Name, Prefix: s.Prefix, Write: string(s.Write), Flag: s.Flag, Registered: s.Registered,
		Git: s.Git, SearchDefault: s.SearchDefault, Untrusted: s.Untrusted, Description: s.Description,
		CommitPrefix: s.CommitPrefix, RequiredFields: s.RequiredFields, StaleDays: s.StaleDays,
	}
}

func adminVault(v catalog.Vault) api.AdminVault {
	out := api.AdminVault{Name: v.Name, Description: v.Description, Dir: v.Dir}
	for _, s := range v.Spaces {
		out.Spaces = append(out.Spaces, adminSpace(v.Name, s))
	}
	return out
}

func (h *handler) vaults(ctx context.Context) (any, error) {
	snap, err := h.current(ctx)
	if err != nil {
		return nil, err
	}
	out := api.AdminVaultsResponse{Vaults: []api.AdminVault{}}
	for _, v := range snap.Vaults {
		av := adminVault(v)
		av.Status = h.vaultStatus(ctx, v.Name, v.Dir)
		out.Vaults = append(out.Vaults, av)
	}
	return out, nil
}

func (h *handler) vaultAdd(ctx context.Context, c call, req api.AdminVaultRequest) (any, error) {
	if err := checkVaultName(req.Name); err != nil {
		return nil, err
	}
	v, err := h.d.Catalog.AddVault(ctx, c.actor(), catalog.VaultInput{Name: req.Name, Description: req.Description})
	if err != nil {
		return nil, h.catErr("vault.add", err)
	}
	return adminVault(v), nil
}

func (h *handler) vaultUpdate(ctx context.Context, c call, req api.AdminVaultRequest) (any, error) {
	if err := checkVaultName(req.Name); err != nil {
		return nil, err
	}
	v, err := h.d.Catalog.UpdateVault(ctx, c.actor(), req.Name, req.Description)
	if err != nil {
		return nil, h.catErr("vault.update", err)
	}
	return adminVault(v), nil
}

func (h *handler) vaultRemove(ctx context.Context, c call, req api.AdminVaultRemoveRequest) (any, error) {
	if err := checkVaultName(req.Name); err != nil {
		return nil, err
	}
	rm, err := h.d.Catalog.RemoveVault(ctx, c.actor(), req.Name, req.Force)
	if err != nil {
		return nil, h.catErr("vault.remove", err)
	}
	resp := api.AdminVaultRemoveResponse{Name: req.Name, Dir: rm.Vault.Dir}
	if len(rm.Unbound) > 0 {
		resp.Unbound = rm.Unbound
	}
	return resp, nil
}

// ---- spaces ----

func (h *handler) spaces(ctx context.Context, r *http.Request) (any, error) {
	name := r.URL.Query().Get("vault")
	if err := checkVaultName(name); err != nil {
		return nil, err
	}
	snap, err := h.current(ctx)
	if err != nil {
		return nil, err
	}
	v, ok := snap.Vault(name)
	if !ok {
		return nil, api.Errorf(api.CodeNotFound, "no vault %q", name)
	}
	out := api.AdminSpacesResponse{Vault: name, Spaces: []api.AdminSpace{}}
	for _, s := range v.Spaces {
		out.Spaces = append(out.Spaces, adminSpace(name, s))
	}
	return out, nil
}

func (h *handler) spaceAdd(ctx context.Context, c call, req api.AdminSpace) (any, error) {
	if err := checkVaultName(req.Vault); err != nil {
		return nil, err
	}
	s, err := h.d.Catalog.AddSpace(ctx, c.actor(), req.Vault, catalog.Space{
		Name: req.Name, Prefix: req.Prefix, Write: catalog.WritePolicy(req.Write), Flag: req.Flag, Registered: req.Registered,
		Git: req.Git, SearchDefault: req.SearchDefault, Untrusted: req.Untrusted, Description: req.Description,
		CommitPrefix: req.CommitPrefix, RequiredFields: req.RequiredFields, StaleDays: req.StaleDays,
	})
	if err != nil {
		return nil, h.catErr("space.add", err)
	}
	return adminSpace(req.Vault, s), nil
}

func (h *handler) spaceUpdate(ctx context.Context, c call, req api.AdminSpaceUpdateRequest) (any, error) {
	if err := checkVaultName(req.Vault); err != nil {
		return nil, err
	}
	p := catalog.SpacePatch{
		Prefix: req.Prefix, Flag: req.Flag, Registered: req.Registered, Git: req.Git, SearchDefault: req.SearchDefault,
		Untrusted: req.Untrusted, Description: req.Description, CommitPrefix: req.CommitPrefix,
		RequiredFields: req.RequiredFields, StaleDays: req.StaleDays,
	}
	if req.Write != nil {
		w := catalog.WritePolicy(*req.Write)
		p.Write = &w
	}
	s, err := h.d.Catalog.UpdateSpace(ctx, c.actor(), req.Vault, req.Name, p)
	if err != nil {
		return nil, h.catErr("space.update", err)
	}
	return adminSpace(req.Vault, s), nil
}

func (h *handler) spaceRemove(ctx context.Context, c call, req api.AdminSpaceRemoveRequest) (any, error) {
	if err := checkVaultName(req.Vault); err != nil {
		return nil, err
	}
	s, err := h.d.Catalog.RemoveSpace(ctx, c.actor(), req.Vault, req.Name)
	if err != nil {
		return nil, h.catErr("space.remove", err)
	}
	return adminSpace(req.Vault, s), nil
}

// ---- users ----

func (h *handler) users(ctx context.Context) (any, error) {
	snap, err := h.current(ctx)
	if err != nil {
		return nil, err
	}
	out := api.AdminUsersResponse{Users: []api.AdminUser{}}
	for _, u := range snap.Users {
		out.Users = append(out.Users, api.AdminUser{Name: u.Name, Disabled: u.Disabled, Keys: u.Keys})
	}
	return out, nil
}

func (h *handler) userAdd(ctx context.Context, c call, req api.AdminUserRequest) (any, error) {
	u, err := h.d.Catalog.AddUser(ctx, c.actor(), req.Name)
	if err != nil {
		return nil, h.catErr("user.add", err)
	}
	return api.AdminUser{Name: u.Name, Disabled: u.Disabled, Keys: u.Keys}, nil
}

func (h *handler) userSetDisabled(disabled bool) func(context.Context, call, api.AdminUserRequest) (any, error) {
	return func(ctx context.Context, c call, req api.AdminUserRequest) (any, error) {
		u, err := h.d.Catalog.SetUserDisabled(ctx, c.actor(), req.Name, disabled)
		if err != nil {
			return nil, h.catErr("user.disable", err)
		}
		return api.AdminUser{Name: u.Name, Disabled: u.Disabled, Keys: u.Keys}, nil
	}
}

// ---- keys ----

func (h *handler) adminKey(k catalog.APIKey) api.AdminKey {
	return api.AdminKey{
		User: k.User, Name: k.Name, Vaults: k.Vaults, Expires: k.ExpiresAt,
		Expired:      k.ExpiresAt != nil && !h.now().Before(*k.ExpiresAt),
		UserDisabled: k.UserDisabled,
		WriteSpaces:  k.WriteSpaces,
	}
}

func (h *handler) keys(ctx context.Context) (any, error) {
	snap, err := h.current(ctx)
	if err != nil {
		return nil, err
	}
	out := api.AdminKeysResponse{Keys: []api.AdminKey{}}
	for _, k := range snap.Keys {
		out.Keys = append(out.Keys, h.adminKey(k))
	}
	return out, nil
}

func (h *handler) keyAdd(ctx context.Context, c call, req api.AdminKeyAddRequest) (any, error) {
	exp, err := catalog.ParseExpires(req.Expires)
	if err != nil {
		return nil, badf("%v", err)
	}
	token, hash, err := auth.NewKey()
	if err != nil {
		return nil, api.Errorf(api.CodeInternal, "generate key: %v", err)
	}
	k, err := h.d.Catalog.AddKey(ctx, c.actor(), catalog.KeyInput{User: req.User, Name: req.Name, SHA256: hash, Vaults: req.Vaults, ExpiresAt: exp, WriteSpaces: req.WriteSpaces})
	if err != nil {
		return nil, h.catErr("key.add", err)
	}
	return api.AdminKeyAddResponse{AdminKey: h.adminKey(k), Token: token}, nil
}

func (h *handler) keyBind(bind bool) func(context.Context, call, api.AdminKeyBindRequest) (any, error) {
	return func(ctx context.Context, c call, req api.AdminKeyBindRequest) (any, error) {
		var k catalog.APIKey
		var err error
		if bind {
			k, err = h.d.Catalog.BindKey(ctx, c.actor(), req.User, req.Name, req.Vault)
		} else {
			k, err = h.d.Catalog.UnbindKey(ctx, c.actor(), req.User, req.Name, req.Vault)
		}
		if err != nil {
			return nil, h.catErr("key.bind", err)
		}
		return h.adminKey(k), nil
	}
}

func (h *handler) keyScope(ctx context.Context, c call, req api.AdminKeyScopeRequest) (any, error) {
	k, err := h.d.Catalog.SetKeyWriteSpaces(ctx, c.actor(), req.User, req.Name, req.Vault, req.WriteSpaces)
	if err != nil {
		return nil, h.catErr("key.scope", err)
	}
	return h.adminKey(k), nil
}

func (h *handler) keyRevoke(ctx context.Context, c call, req api.AdminKeyRevokeRequest) (any, error) {
	k, err := h.d.Catalog.RevokeKey(ctx, c.actor(), req.User, req.Name)
	if err != nil {
		return nil, h.catErr("key.revoke", err)
	}
	return api.AdminKey{User: k.User, Name: k.Name, Vaults: k.Vaults}, nil
}

// ---- whoami ----

func (h *handler) whoami(c call) (any, error) {
	if c.sess != nil {
		exp := c.sess.expires
		return api.AdminWhoamiResponse{Account: c.admin, MustChangePassword: c.sess.mustChange, Expires: &exp}, nil
	}
	resp := api.AdminWhoamiResponse{Key: c.admin}
	if h.d.Admins != nil {
		if p, err := h.d.Admins().Lookup("admin", c.admin, h.now()); err == nil {
			resp.Expires = p.Expires
		}
	}
	return resp, nil
}

// ---- audit ----

func (h *handler) audit(ctx context.Context, r *http.Request) (any, error) {
	limit := defaultAudit
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return nil, badf("limit must be a positive number")
		}
		limit = min(n, maxAudit)
	}
	var before int64
	if v := r.URL.Query().Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			return nil, badf("before must be a positive audit id")
		}
		before = n
	}
	entries, err := h.d.Catalog.ListAudit(ctx, limit, before)
	if err != nil {
		return nil, api.Errorf(api.CodeInternal, "%v", err)
	}
	out := api.AdminAuditResponse{Entries: make([]api.AdminAuditEntry, 0, len(entries))}
	for _, e := range entries {
		ae := api.AdminAuditEntry{ID: e.ID, Time: e.Time, Admin: e.Actor, Op: e.Op, Target: e.Target, Source: e.Source}
		if e.Detail != "" && e.Detail != "{}" {
			ae.Detail = json.RawMessage(e.Detail)
		}
		out.Entries = append(out.Entries, ae)
	}
	return out, nil
}

// record writes an audit row for something that changed no catalog content
// (a login, an import). A failure is logged: the operation already happened.
func (h *handler) record(c call, op, target string, detail any) {
	if err := h.d.Catalog.Record(context.Background(), c.actor(), op, target, detail); err != nil {
		h.log.Error("admin audit record failed", "op", op, "target", target, "err", err.Error())
	}
}

// ---- catalog backup ----

func (h *handler) catalogBackup(ctx context.Context, _ *http.Request, c call) (any, error) {
	b, err := h.d.Catalog.Backup(ctx, c.actor())
	if err != nil {
		return nil, api.Errorf(api.CodeInternal, "catalog backup: %v", err)
	}
	return &download{
		path: b.Name(), contentType: "application/vnd.sqlite3",
		name:    "obs-srv-catalog-" + time.Now().UTC().Format("2006-01-02") + ".db",
		release: func() { _ = b.Close() },
	}, nil
}

// vaultStatus is what the vault listing shows next to each vault: whether it
// is serving, its size on disk, its notes and its newest commit.
func (h *handler) vaultStatus(ctx context.Context, name, dir string) *api.AdminVaultStatus {
	st := &api.AdminVaultStatus{}
	var sd VaultData
	var running bool
	if h.d.Vault != nil {
		sd, running = h.d.Vault(name)
	}
	switch {
	case !running:
		st.NotReady = "not running"
	case sd.Status != nil:
		ready, why, notes := sd.Status()
		st.Ready, st.NotReady, st.Notes = ready, why, notes
	default:
		st.Ready = true
	}
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				st.SizeBytes += info.Size()
			}
		}
		return nil
	})
	g := gitx.New(dir)
	if out, err := g.Run(ctx, "log", "-1", "--format=%H%x1f%cI"); err == nil && out != "" {
		hash, when, _ := strings.Cut(out, "\x1f")
		st.HeadCommit = hash
		if t, err := time.Parse(time.RFC3339, when); err == nil {
			st.HeadTime = &t
		}
	}
	return st
}
