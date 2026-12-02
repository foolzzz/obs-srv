package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"

	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
)

const maxLoginBody = 8 << 10

// maxBcrypt bounds the bcrypt checks running at once (about 250 ms of CPU
// each at cost 12), so a burst of logins cannot occupy every core.
const maxBcrypt = 2

// fallbackDummyHash is compared when the random one could not be built.
const fallbackDummyHash = "$2a$10$sgrMV.2KJCfiXQaC3AKaRezWPk6gv04Gt1DEZGqv78yoOqYbqVDsi"

// bcrypt runs f (a password check or hash) holding one of the maxBcrypt
// slots, waiting for one no longer than the request lives.
func (h *handler) bcrypt(ctx context.Context, f func()) error {
	select {
	case h.sem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-h.sem }()
	f()
	return nil
}

// login exchanges an account name and password for a session token. It is the
// one endpoint that needs no bearer token. The attempt is counted before the
// password is checked and given back when it was right; a blocked address is
// refused without checking the password (a password is guessable, unlike a
// key), and a wrong name costs the same bcrypt time as a wrong password.
func (h *handler) login(w http.ResponseWriter, r *http.Request) {
	info := infoFrom(r.Context())
	info.op = "login"
	ip := clientIP(r)
	var req api.AdminLoginRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxLoginBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		h.fail(w, r, api.Errorf(api.CodeBadRequest, "invalid JSON body"), 0)
		return
	}
	att, wait, ok := h.limiter.begin(ip)
	if !ok {
		h.rateLimited(w, info, wait)
		return
	}
	acct, found := h.account(req.Name)
	hash, pw := h.dummy, req.Password
	if found && len(pw) <= config.MaxAdminPasswordBytes {
		hash = acct.PasswordBcrypt
	} else {
		found = false // unknown name, or bytes past what bcrypt reads: a wrong password
		pw = pw[:min(len(pw), config.MaxAdminPasswordBytes)]
	}
	match := false
	if err := h.bcrypt(r.Context(), func() { match = config.CheckAdminPassword(hash, pw) }); err != nil {
		att.release() // the client went away before any check
		return
	}
	if !match || !found {
		h.d.Metrics.AdminAuthFailure()
		h.log.Warn("admin authentication failed", "reason", "bad_login", "remote", ip)
		info.result = "unauthorized"
		if att.tripped {
			h.rateLimited(w, info, blockFor)
			return
		}
		h.writeErr(w, api.Errorf(api.CodeUnauthorized, "invalid account or password"), 0)
		return
	}
	att.release()
	tok, exp, err := h.sess.create(acct.Name, acct.PasswordBcrypt)
	if err != nil {
		h.fail(w, r, api.Errorf(api.CodeInternal, "create session"), 0)
		return
	}
	info.admin = acct.Name
	h.writeJSON(w, api.AdminLoginResponse{Token: tok, ExpiresAt: exp, MustChangePassword: acct.MustChangePassword})
}

// logout ends the session it is called with.
func (h *handler) logout(c call) (any, error) {
	if c.sess == nil {
		return nil, api.Errorf(api.CodeForbidden, "an admin key has no session to end")
	}
	h.sess.drop(c.sess.key)
	return struct{}{}, nil
}

// passwd changes the password of the account the session belongs to, clears
// must_change_password, and ends the account's other sessions. A wrong old
// password is a password guess: it counts toward the same per-address block as
// a failed login.
func (h *handler) passwd(ctx context.Context, c call, req api.AdminPasswdRequest) (any, error) {
	if c.sess == nil {
		return nil, api.Errorf(api.CodeForbidden, "an admin key has no password; log in with an account to change its password")
	}
	if err := config.CheckNewAdminPassword(req.Old, req.New); err != nil {
		return nil, badf("%v", err)
	}
	att, _, ok := h.limiter.begin(c.source)
	if !ok {
		return nil, api.Errorf(api.CodeRateLimited, "too many failed password attempts from this address; wait a few minutes")
	}
	acct, found := h.account(c.admin)
	match := false
	if err := h.bcrypt(ctx, func() { match = found && config.CheckAdminPassword(acct.PasswordBcrypt, req.Old) }); err != nil {
		att.release()
		return nil, api.Errorf(api.CodeInternal, "request cancelled")
	}
	if !match {
		h.d.Metrics.AdminAuthFailure()
		h.log.Warn("admin authentication failed", "reason", "bad_old_password", "remote", c.source)
		if att.tripped {
			return nil, api.Errorf(api.CodeRateLimited, "too many failed password attempts from this address; wait a few minutes")
		}
		return nil, badf("the old password is wrong")
	}
	att.release()
	var newHash string
	var herr error
	if err := h.bcrypt(ctx, func() { newHash, herr = config.HashAdminPassword(req.New) }); err != nil || herr != nil {
		return nil, api.Errorf(api.CodeInternal, "hash password")
	}
	ctx = context.WithoutCancel(ctx)
	h.sess.setPending(c.sess.key, newHash)
	done := false
	defer func() { h.sess.rekey(c.sess.key, c.admin, newHash, done) }()
	_, err := h.d.Config.TransactAdminAccounts(func(a *[]config.AdminAccount) error {
		for i := range *a {
			if (*a)[i].Name != c.admin {
				continue
			}
			// Under the lock again: the account may have changed since the check above.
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
	config.RemoveInitialPassword(h.d.Config.ConfigFile)
	h.log.Info("admin change", "op", "admin.passwd", "target", c.admin, "admin", c.admin, "remote", c.source)
	return api.AdminPasswdResponse{Name: c.admin}, nil
}

// freshConfig reports whether the config file has neither an admins nor an
// admin_accounts key (an operator who removed the last credential leaves an
// empty list, and must not get the default account back).
func freshConfig(cfg *config.Config) bool {
	raw, err := os.ReadFile(cfg.ConfigFile)
	return err == nil && config.CredentialKeysAbsent(raw)
}

var errAccountsExist = errors.New("an admin credential exists")

// EnsureDefaultAccount creates the account admin on a fresh config (no admin
// key, no admin account, and neither key in the file) with a random initial
// password that must be changed at the first login. Only the bcrypt hash goes
// into the config; the plaintext is written once to the initial-admin-password
// file next to the config file (mode 0600, never staged in the history, never
// logged). The creation is one config transaction with a history commit by
// "local". It returns the config to run with (the new one when the account was
// created, cfg otherwise) and the path of the password file.
func EnsureDefaultAccount(ctx context.Context, cfg *config.Config, hist *History) (next *config.Config, pwFile string, err error) {
	if len(cfg.AdminAccounts)+len(cfg.Admins) > 0 || !freshConfig(cfg) {
		return cfg, "", nil
	}
	pw, err := config.NewInitialPassword()
	if err != nil {
		return cfg, "", err
	}
	hash, err := config.HashAdminPassword(pw)
	if err != nil {
		return cfg, "", err
	}
	if hist == nil {
		hist = NewHistory(cfg.ConfigFile)
	}
	written := false
	ch, err := cfg.TransactAdminAccounts(func(a *[]config.AdminAccount) error {
		// Re-check under the lock: the local commands may have just added one.
		cur, err := config.Reload(cfg)
		if err != nil {
			return err
		}
		if len(cur.AdminAccounts)+len(cur.Admins) > 0 || !freshConfig(cfg) {
			return errAccountsExist
		}
		if pwFile, err = config.WriteInitialPassword(cfg.ConfigFile, pw); err != nil {
			return err
		}
		written = true
		*a = append(*a, config.AdminAccount{Name: config.DefaultAdminName, PasswordBcrypt: hash, MustChangePassword: true})
		return nil
	}, config.Steps{
		Ensure: func() error { return hist.Ensure(ctx) },
		Record: func() error {
			_, err := hist.Record(ctx, LocalAuthor, "admin.account.default", config.DefaultAdminName, LocalAuthor)
			return err
		},
	})
	if err != nil {
		if written {
			config.RemoveInitialPassword(cfg.ConfigFile) // no account, so no password to keep
		}
		if errors.Is(err, errAccountsExist) {
			err = nil
		}
		return cfg, "", err
	}
	return ch.Next, pwFile, nil
}
