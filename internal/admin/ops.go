package admin

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/pkg/api"
)

func badf(format string, args ...any) *api.Error {
	return api.Errorf(api.CodeBadRequest, format, args...)
}

// apply runs one change as a transaction under the config lock: snapshot of
// hand edits, edit, apply to the running server, history commit. If the server
// cannot apply the new file or the commit fails, the previous file content is
// put back (and applied) when the file is still what this change wrote, so a
// failed call leaves no trace. The local admin-key command takes the same
// lock, so the two never interleave.
func (h *handler) apply(ctx context.Context, c call, op, target string, fn func(*config.Doc) error) (*config.Config, error) {
	// Detached from the request: a change that is half done must finish or be
	// rolled back even if the client goes away.
	ctx = context.WithoutCancel(ctx)
	ch, err := h.d.Config.Transact(fn, config.Steps{
		Ensure: func() error { return h.hist.Ensure(ctx) },
		Apply:  h.d.Reload,
		Record: func() error {
			_, err := h.hist.Record(ctx, c.admin, op, target, c.source)
			return err
		},
	})
	if err != nil {
		return nil, h.txError(op, err)
	}
	h.log.Info("admin change", "op", op, "target", target, "admin", c.admin, "remote", c.source)
	return ch.Next, nil
}

// txError turns the error of a config transaction into the API error.
func (h *handler) txError(op string, err error) error {
	var inv *config.InvalidError
	if errors.As(err, &inv) {
		return badf("%v", inv)
	}
	var ae *api.Error
	if errors.As(err, &ae) {
		return ae
	}
	h.log.Error("admin change failed", "op", op, "err", err.Error())
	return api.Errorf(api.CodeInternal, "%v", err)
}

// current reads and validates the config file as it is now.
func (h *handler) current() (*config.Config, error) {
	cfg, err := config.Reload(h.d.Config)
	if err != nil {
		return nil, api.Errorf(api.CodeInternal, "%v", err)
	}
	return cfg, nil
}

func checkSpaceName(s string) error {
	if !api.ValidSpaceName(s) {
		return badf("invalid space name %q (want lowercase letters, digits and '-', 1 to 32 characters, not starting with '-')", s)
	}
	return nil
}

func checkName(what, s string) error {
	if !config.ValidName(s) {
		return badf("invalid %s name %q (want letters, digits, '.', '_' and '-', 1 to 64 characters)", what, s)
	}
	return nil
}

func specDir(cfg *config.Config, name string) string {
	for _, sp := range cfg.SpaceSpecs() {
		if sp.Name == name {
			return sp.Dir
		}
	}
	return ""
}

// ---- spaces ----

func (h *handler) spaces(ctx context.Context) (any, error) {
	cfg, err := h.current()
	if err != nil {
		return nil, err
	}
	out := api.AdminSpacesResponse{Spaces: []api.AdminSpace{}}
	for _, sp := range cfg.SpaceSpecs() {
		s := api.AdminSpace{Name: sp.Name, Description: sp.Description, Dir: sp.Dir}
		s.Status = h.spaceStatus(ctx, sp.Name, sp.Dir)
		out.Spaces = append(out.Spaces, s)
	}
	return out, nil
}

const noSpacesSection = "this config has no \"spaces\" section: it serves one vault at the vault directory, and a space cannot be added next to it. List the spaces in the config file first"

func findSpace(doc *config.Doc, name string) int {
	for i, s := range doc.Spaces {
		if s.Name == name {
			return i
		}
	}
	return -1
}

func (h *handler) spaceAdd(ctx context.Context, c call, req api.AdminSpaceRequest) (any, error) {
	if err := checkSpaceName(req.Name); err != nil {
		return nil, err
	}
	cfg, err := h.apply(ctx, c, "space.add", req.Name, func(d *config.Doc) error {
		if len(d.Spaces) == 0 {
			return badf(noSpacesSection)
		}
		if findSpace(d, req.Name) >= 0 {
			return api.Errorf(api.CodeConflict, "space %q already exists", req.Name)
		}
		d.Spaces = append(d.Spaces, config.Space{Name: req.Name, Description: req.Description})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return api.AdminSpace{Name: req.Name, Description: req.Description, Dir: specDir(cfg, req.Name)}, nil
}

func (h *handler) spaceUpdate(ctx context.Context, c call, req api.AdminSpaceRequest) (any, error) {
	if err := checkSpaceName(req.Name); err != nil {
		return nil, err
	}
	cfg, err := h.apply(ctx, c, "space.update", req.Name, func(d *config.Doc) error {
		i := findSpace(d, req.Name)
		if i < 0 {
			return api.Errorf(api.CodeNotFound, "no space %q", req.Name)
		}
		d.Spaces[i].Description = req.Description
		return nil
	})
	if err != nil {
		return nil, err
	}
	return api.AdminSpace{Name: req.Name, Description: req.Description, Dir: specDir(cfg, req.Name)}, nil
}

func (h *handler) spaceRemove(ctx context.Context, c call, req api.AdminSpaceRemoveRequest) (any, error) {
	if err := checkSpaceName(req.Name); err != nil {
		return nil, err
	}
	resp := api.AdminSpaceRemoveResponse{Name: req.Name}
	_, err := h.apply(ctx, c, "space.remove", req.Name, func(d *config.Doc) error {
		i := findSpace(d, req.Name)
		if i < 0 {
			return api.Errorf(api.CodeNotFound, "no space %q", req.Name)
		}
		if len(d.Spaces) == 1 {
			return badf("space %q is the last one; the server needs at least one", req.Name)
		}
		resp.Dir = d.Spaces[i].Dir
		if resp.Dir == "" {
			resp.Dir = filepath.Join(h.d.Config.VaultDir, req.Name)
		}
		resp.Unbound = nil
		var stranded []string
		for ui := range d.Users {
			for ki := range d.Users[ui].Keys {
				k := &d.Users[ui].Keys[ki]
				at := indexOf(k.Spaces, req.Name)
				if at < 0 {
					continue
				}
				id := d.Users[ui].Name + "/" + k.Name
				resp.Unbound = append(resp.Unbound, id)
				if !req.Force {
					continue
				}
				k.Spaces = append(append([]string(nil), k.Spaces[:at]...), k.Spaces[at+1:]...)
				if len(k.Spaces) == 0 {
					stranded = append(stranded, id)
				}
			}
		}
		if len(resp.Unbound) > 0 && !req.Force {
			return api.Errorf(api.CodeConflict, "keys are still bound to space %q: %s (retry with force to unbind them)", req.Name, strings.Join(resp.Unbound, ", "))
		}
		if len(stranded) > 0 {
			return badf("removing space %q would leave keys with no space: %s; revoke them or bind another space first", req.Name, strings.Join(stranded, ", "))
		}
		d.Spaces = append(d.Spaces[:i:i], d.Spaces[i+1:]...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func indexOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}

// ---- users ----

func (h *handler) users() (any, error) {
	cfg, err := h.current()
	if err != nil {
		return nil, err
	}
	out := api.AdminUsersResponse{Users: []api.AdminUser{}}
	for _, cl := range cfg.Callers {
		out.Users = append(out.Users, api.AdminUser{Name: cl.Name, Legacy: true, Keys: 1})
	}
	for _, u := range cfg.Users {
		out.Users = append(out.Users, api.AdminUser{Name: u.Name, Disabled: u.Disabled, Keys: len(u.Keys)})
	}
	sort.Slice(out.Users, func(i, j int) bool { return out.Users[i].Name < out.Users[j].Name })
	return out, nil
}

func hasCaller(d *config.Doc, name string) bool {
	for _, cl := range d.Callers {
		if cl.Name == name {
			return true
		}
	}
	return false
}

func findUser(d *config.Doc, name string) (*config.User, error) {
	for i := range d.Users {
		if d.Users[i].Name == name {
			return &d.Users[i], nil
		}
	}
	if hasCaller(d, name) {
		return nil, badf("%q is a legacy caller defined under \"callers\" in the config file; the admin interface does not change those", name)
	}
	return nil, api.Errorf(api.CodeNotFound, "no user %q (create it with user add)", name)
}

func (h *handler) userAdd(ctx context.Context, c call, req api.AdminUserRequest) (any, error) {
	if err := checkName("user", req.Name); err != nil {
		return nil, err
	}
	_, err := h.apply(ctx, c, "user.add", req.Name, func(d *config.Doc) error {
		if hasCaller(d, req.Name) {
			return api.Errorf(api.CodeConflict, "%q is already a legacy caller", req.Name)
		}
		for _, u := range d.Users {
			if u.Name == req.Name {
				return api.Errorf(api.CodeConflict, "user %q already exists", req.Name)
			}
		}
		d.Users = append(d.Users, config.User{Name: req.Name, Keys: []config.Key{}})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return api.AdminUser{Name: req.Name}, nil
}

func (h *handler) userSetDisabled(disabled bool) func(context.Context, call, api.AdminUserRequest) (any, error) {
	op := "user.enable"
	if disabled {
		op = "user.disable"
	}
	return func(ctx context.Context, c call, req api.AdminUserRequest) (any, error) {
		if err := checkName("user", req.Name); err != nil {
			return nil, err
		}
		var out api.AdminUser
		_, err := h.apply(ctx, c, op, req.Name, func(d *config.Doc) error {
			u, err := findUser(d, req.Name)
			if err != nil {
				return err
			}
			u.Disabled = disabled
			out = api.AdminUser{Name: u.Name, Disabled: u.Disabled, Keys: len(u.Keys)}
			return nil
		})
		if err != nil {
			return nil, err
		}
		return out, nil
	}
}

// ---- keys ----

func adminKey(k config.KeySpec, legacy bool, now time.Time) api.AdminKey {
	return api.AdminKey{
		User: k.User, Name: k.Key, Spaces: k.Spaces, Expires: k.Expires,
		Expired:      k.Expires != nil && !now.Before(*k.Expires),
		UserDisabled: k.Disabled, Legacy: legacy,
	}
}

func (h *handler) keys() (any, error) {
	cfg, err := h.current()
	if err != nil {
		return nil, err
	}
	legacy := map[string]bool{}
	for _, cl := range cfg.Callers {
		legacy[cl.Name] = true
	}
	out := api.AdminKeysResponse{Keys: []api.AdminKey{}}
	for _, k := range cfg.KeySpecs() {
		out.Keys = append(out.Keys, adminKey(k, legacy[k.User] && k.User == k.Key, h.now()))
	}
	sort.Slice(out.Keys, func(i, j int) bool {
		if out.Keys[i].User != out.Keys[j].User {
			return out.Keys[i].User < out.Keys[j].User
		}
		return out.Keys[i].Name < out.Keys[j].Name
	})
	return out, nil
}

func findKey(u *config.User, name string) int {
	for i, k := range u.Keys {
		if k.Name == name {
			return i
		}
	}
	return -1
}

// keyOut looks up the key in the new config for the response.
func (h *handler) keyOut(cfg *config.Config, user, key string) api.AdminKey {
	for _, k := range cfg.KeySpecs() {
		if k.User == user && k.Key == key {
			return adminKey(k, false, h.now())
		}
	}
	return api.AdminKey{User: user, Name: key}
}

func (h *handler) keyAdd(ctx context.Context, c call, req api.AdminKeyAddRequest) (any, error) {
	if err := checkName("user", req.User); err != nil {
		return nil, err
	}
	if err := checkName("key", req.Name); err != nil {
		return nil, err
	}
	if len(req.Spaces) == 0 {
		return nil, badf("a key needs at least one space")
	}
	for _, s := range req.Spaces {
		if err := checkSpaceName(s); err != nil {
			return nil, err
		}
	}
	exp, err := config.ParseExpires(req.Expires)
	if err != nil {
		return nil, badf("%v", err)
	}
	if exp != nil && !exp.After(h.now()) {
		return nil, badf("expires %q is in the past", req.Expires)
	}
	token, hash, err := auth.NewKey()
	if err != nil {
		return nil, api.Errorf(api.CodeInternal, "generate key: %v", err)
	}
	cfg, err := h.apply(ctx, c, "key.add", req.User+"/"+req.Name, func(d *config.Doc) error {
		u, err := findUser(d, req.User)
		if err != nil {
			return err
		}
		if findKey(u, req.Name) >= 0 {
			return api.Errorf(api.CodeConflict, "user %q already has a key %q", req.User, req.Name)
		}
		u.Keys = append(u.Keys, config.Key{Name: req.Name, SHA256: hash, Spaces: append([]string(nil), req.Spaces...), Expires: req.Expires})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return api.AdminKeyAddResponse{AdminKey: h.keyOut(cfg, req.User, req.Name), Token: token}, nil
}

func (h *handler) keyBind(bind bool) func(context.Context, call, api.AdminKeyBindRequest) (any, error) {
	op := "key.unbind"
	if bind {
		op = "key.bind"
	}
	return func(ctx context.Context, c call, req api.AdminKeyBindRequest) (any, error) {
		if err := checkName("user", req.User); err != nil {
			return nil, err
		}
		if err := checkName("key", req.Name); err != nil {
			return nil, err
		}
		if err := checkSpaceName(req.Space); err != nil {
			return nil, err
		}
		cfg, err := h.apply(ctx, c, op, req.User+"/"+req.Name+":"+req.Space, func(d *config.Doc) error {
			u, err := findUser(d, req.User)
			if err != nil {
				return err
			}
			ki := findKey(u, req.Name)
			if ki < 0 {
				return api.Errorf(api.CodeNotFound, "user %q has no key %q", req.User, req.Name)
			}
			k := &u.Keys[ki]
			at := indexOf(k.Spaces, req.Space)
			switch {
			case bind && at >= 0:
				return api.Errorf(api.CodeConflict, "key %s/%s is already bound to %q", req.User, req.Name, req.Space)
			case bind:
				k.Spaces = append(append([]string(nil), k.Spaces...), req.Space)
			case at < 0:
				return api.Errorf(api.CodeNotFound, "key %s/%s is not bound to %q", req.User, req.Name, req.Space)
			case len(k.Spaces) == 1:
				return badf("key %s/%s is bound to %q only; a key keeps at least one space (revoke it instead)", req.User, req.Name, req.Space)
			default:
				k.Spaces = append(append([]string(nil), k.Spaces[:at]...), k.Spaces[at+1:]...)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		return h.keyOut(cfg, req.User, req.Name), nil
	}
}

func (h *handler) keyRevoke(ctx context.Context, c call, req api.AdminKeyRevokeRequest) (any, error) {
	if err := checkName("user", req.User); err != nil {
		return nil, err
	}
	if err := checkName("key", req.Name); err != nil {
		return nil, err
	}
	var out api.AdminKey
	_, err := h.apply(ctx, c, "key.revoke", req.User+"/"+req.Name, func(d *config.Doc) error {
		u, err := findUser(d, req.User)
		if err != nil {
			return err
		}
		ki := findKey(u, req.Name)
		if ki < 0 {
			return api.Errorf(api.CodeNotFound, "user %q has no key %q", req.User, req.Name)
		}
		out = api.AdminKey{User: u.Name, Name: u.Keys[ki].Name, Spaces: append([]string(nil), u.Keys[ki].Spaces...)}
		u.Keys = append(u.Keys[:ki:ki], u.Keys[ki+1:]...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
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
	entries, err := h.hist.Log(ctx, limit)
	if err != nil {
		return nil, api.Errorf(api.CodeInternal, "%v", err)
	}
	if entries == nil {
		entries = []api.AdminAuditEntry{}
	}
	return api.AdminAuditResponse{Entries: entries}, nil
}

// spaceStatus is what the space listing shows next to each space: whether it
// is serving, its size on disk, its notes and its newest commit.
func (h *handler) spaceStatus(ctx context.Context, name, dir string) *api.AdminSpaceStatus {
	st := &api.AdminSpaceStatus{}
	var sd SpaceData
	var running bool
	if h.d.Space != nil {
		sd, running = h.d.Space(name)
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
