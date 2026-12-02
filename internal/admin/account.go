package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
)

const maxLoginBody = 8 << 10

// login exchanges an account name and password for a session token. It is the
// one endpoint that needs no bearer token. A blocked address is refused
// without checking the password (a password is guessable, unlike a key), and
// a wrong name costs the same bcrypt time as a wrong password.
func (h *handler) login(w http.ResponseWriter, r *http.Request) {
	info := infoFrom(r.Context())
	info.op = "login"
	ip := clientIP(r)
	if wait, blocked := h.limiter.blocked(ip); blocked {
		h.rateLimited(w, info, wait)
		return
	}
	var req api.AdminLoginRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxLoginBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		h.fail(w, r, api.Errorf(api.CodeBadRequest, "invalid JSON body"), 0)
		return
	}
	acct, found := h.account(req.Name)
	hash := h.dummy
	if found {
		hash = acct.PasswordBcrypt
	}
	if !config.CheckAdminPassword(hash, req.Password) || !found {
		h.d.Metrics.AdminAuthFailure()
		h.log.Warn("admin authentication failed", "reason", "bad_login", "remote", ip)
		info.result = "unauthorized"
		if h.limiter.fail(ip) {
			h.rateLimited(w, info, blockFor)
			return
		}
		h.writeErr(w, api.Errorf(api.CodeUnauthorized, "invalid account or password"), 0)
		return
	}
	tok, exp, err := h.sess.create(acct.Name, acct.PasswordBcrypt)
	if err != nil {
		h.fail(w, r, api.Errorf(api.CodeInternal, "create session"), 0)
		return
	}
	info.admin = acct.Name
	h.writeJSON(w, api.AdminLoginResponse{Token: tok, ExpiresAt: exp, MustChangePassword: acct.MustChangePassword})
}

// passwd changes the password of the account the session belongs to, clears
// must_change_password, and ends the account's other sessions.
func (h *handler) passwd(ctx context.Context, c call, req api.AdminPasswdRequest) (any, error) {
	if c.sess == nil {
		return nil, api.Errorf(api.CodeForbidden, "an admin key has no password; log in with an account to change its password")
	}
	if err := config.CheckNewAdminPassword(req.Old, req.New); err != nil {
		return nil, badf("%v", err)
	}
	newHash, err := config.HashAdminPassword(req.New)
	if err != nil {
		return nil, api.Errorf(api.CodeInternal, "hash password")
	}
	ctx = context.WithoutCancel(ctx)
	h.sess.setPending(c.sess.key, newHash)
	done := false
	defer func() { h.sess.rekey(c.sess.key, c.admin, newHash, done) }()
	_, err = h.d.Config.TransactAdminAccounts(func(a *[]config.AdminAccount) error {
		for i := range *a {
			if (*a)[i].Name != c.admin {
				continue
			}
			if !config.CheckAdminPassword((*a)[i].PasswordBcrypt, req.Old) {
				return badf("the old password is wrong")
			}
			(*a)[i].PasswordBcrypt, (*a)[i].MustChangePassword = newHash, false
			return nil
		}
		return api.Errorf(api.CodeNotFound, "no admin account %q", c.admin)
	}, config.Steps{
		Ensure: func() error { return h.hist.Ensure(ctx) },
		Apply:  h.d.Reload,
		Record: func() error {
			_, err := h.hist.Record(ctx, c.admin, "admin.passwd", c.admin, c.source)
			return err
		},
	})
	if err != nil {
		return nil, h.txError("admin.passwd", err)
	}
	done = true
	h.log.Info("admin change", "op", "admin.passwd", "target", c.admin, "admin", c.admin, "remote", c.source)
	return api.AdminPasswdResponse{Name: c.admin}, nil
}

var errAccountsExist = errors.New("an admin credential exists")

// EnsureDefaultAccount creates the default account admin/admin123 (it must
// change the password at its first login) when the config holds no admin
// account and no admin key. It is one config transaction with a history
// commit by "local". It returns the config to run with: the new one when the
// account was created, cfg otherwise.
func EnsureDefaultAccount(ctx context.Context, cfg *config.Config, hist *History) (*config.Config, bool, error) {
	if len(cfg.AdminAccounts)+len(cfg.Admins) > 0 {
		return cfg, false, nil
	}
	hash, err := config.HashAdminPassword(config.DefaultAdminPassword)
	if err != nil {
		return cfg, false, err
	}
	if hist == nil {
		hist = NewHistory(cfg.ConfigFile)
	}
	ch, err := cfg.TransactAdminAccounts(func(a *[]config.AdminAccount) error {
		// Re-check under the lock: the local commands may have just added one.
		cur, err := config.Reload(cfg)
		if err != nil {
			return err
		}
		if len(cur.AdminAccounts)+len(cur.Admins) > 0 {
			return errAccountsExist
		}
		*a = append(*a, config.AdminAccount{Name: config.DefaultAdminName, PasswordBcrypt: hash, MustChangePassword: true})
		return nil
	}, config.Steps{
		Ensure: func() error { return hist.Ensure(ctx) },
		Record: func() error {
			_, err := hist.Record(ctx, LocalAuthor, "admin.account.default", config.DefaultAdminName, LocalAuthor)
			return err
		},
	})
	if errors.Is(err, errAccountsExist) {
		return cfg, false, nil
	}
	if err != nil {
		return cfg, false, err
	}
	return ch.Next, true, nil
}
