// Package admin is the admin interface: a small JSON API, served on its own
// loopback listener, that changes the catalog (vaults and their spaces,
// users, API keys). Each change is one catalog transaction with its audit
// row, applied to the running server before the call returns.
//
// Admin keys and admin accounts (name and bcrypt password hash) live in the
// catalog too. Both authenticate here and nowhere else; an account logs in for
// a session token. The interface cannot create, list or change admin keys:
// only the local obs-srv admin-key command does. Of the accounts it only
// changes the password of the account a session belongs to.
package admin

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/catalog"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/internal/metrics"
	"github.com/foolzzz/obs-srv/pkg/api"
)

const (
	maxBody      = 1 << 20
	defaultAudit = 50
	maxAudit     = 500
)

// Deps is what the admin interface needs from the running server.
type Deps struct {
	// Catalog is changed by every admin operation and holds the audit log.
	Catalog *catalog.Catalog
	// Admins returns the current admin key registry (it changes with the catalog).
	Admins func() *auth.Registry
	// Accounts returns the current admin accounts (they change with the catalog).
	Accounts func() []catalog.AdminAccount
	// Vault returns what a backup needs of the running vault name; nil or
	// ok=false means no such vault.
	Vault func(name string) (VaultData, bool)
	// Import swaps an extracted directory in as the content of a vault (see
	// app.host.importVault); it returns the directory that kept the previous
	// content, if any. nil disables import.
	Import func(ctx context.Context, vault, dir string, force bool) (replaced string, err error)
	// ImportLimits caps one import; zero values mean the defaults.
	ImportLimits Limits
	Metrics      *metrics.Metrics
	Logger       *slog.Logger
	Now          func() time.Time // nil = time.Now
}

type handler struct {
	d        Deps
	log      *slog.Logger
	now      func() time.Time
	importMu sync.Mutex // one import extraction at a time
	snapMu   sync.Mutex
	snaps    map[string]int // running backups and archives per vault
	limiter  *limiter
	sess     *sessions
	dummy    string        // bcrypt hash compared when a login names no such account
	sem      chan struct{} // bounds concurrent bcrypt checks
	mux      *http.ServeMux
}

// New returns the admin handler.
func New(d Deps) http.Handler {
	h := &handler{d: d, log: d.Logger, now: d.Now}
	if h.log == nil {
		h.log = slog.Default()
	}
	if h.now == nil {
		h.now = time.Now
	}
	h.snaps = map[string]int{}
	sweepSnapshots(h.log)
	h.limiter = newLimiter(h.now)
	h.sess = newSessions(h.now)
	// A real hash of a random password at the production cost, so that an
	// unknown account name costs the same bcrypt time as a wrong password.
	h.sem = make(chan struct{}, maxBcrypt)
	var err error
	if h.dummy, err = config.HashAdminPassword(rand.Text()); err != nil {
		h.log.Error("admin: cannot build the dummy password hash; an unknown account name will be answered faster than a wrong password", "err", err.Error())
		h.dummy = fallbackDummyHash
	}
	h.mux = http.NewServeMux()
	h.routes()
	return h
}

// reqInfo is filled in by the handlers for the access log and metrics.
type reqInfo struct {
	op, admin, result string
	w                 http.ResponseWriter // for handlers that tune the connection (uploads and downloads)
}

type infoKey struct{}

func infoFrom(ctx context.Context) *reqInfo {
	i, _ := ctx.Value(infoKey{}).(*reqInfo)
	return i
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := h.now()
	sw := &statusWriter{ResponseWriter: w}
	info := &reqInfo{op: "unknown", admin: "-", result: "ok", w: sw}
	r = r.WithContext(context.WithValue(r.Context(), infoKey{}, info))
	w.Header().Set("Cache-Control", "no-store")
	h.mux.ServeHTTP(sw, r)
	if sw.status == 0 {
		sw.status = http.StatusOK
	}
	h.d.Metrics.AdminRequest(info.op, info.result)
	// Never the body, the query string or the Authorization header.
	h.log.Info("admin request", "op", info.op, "admin", info.admin, "method", r.Method,
		"status", sw.status, "result", info.result, "duration_ms", float64(h.now().Sub(start).Microseconds())/1000, "remote", clientIP(r))
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (h *handler) routes() {
	h.route(http.MethodGet, api.PathAdminVaults, "vault.list", func(ctx context.Context, _ *http.Request, _ call) (any, error) { return h.vaults(ctx) })
	h.route(http.MethodGet, api.PathAdminUsers, "user.list", func(ctx context.Context, _ *http.Request, _ call) (any, error) { return h.users(ctx) })
	h.route(http.MethodGet, api.PathAdminKeys, "key.list", func(ctx context.Context, _ *http.Request, _ call) (any, error) { return h.keys(ctx) })
	h.route(http.MethodGet, api.PathAdminSpaces, "space.list", func(ctx context.Context, r *http.Request, _ call) (any, error) { return h.spaces(ctx, r) })
	post(h, api.PathAdminSpaceAdd, "space.add", h.spaceAdd)
	post(h, api.PathAdminSpaceUpdate, "space.update", h.spaceUpdate)
	post(h, api.PathAdminSpaceRemove, "space.remove", h.spaceRemove)
	h.route(http.MethodGet, api.PathAdminCatalogBackup, "catalog.backup", h.catalogBackup)
	h.mux.Handle("POST "+api.PathAdminLogin, http.HandlerFunc(h.login))
	h.mux.Handle(api.PathAdminLogin, h.methodNotAllowed("login", http.MethodPost))
	post(h, api.PathAdminPasswd, "passwd", h.passwd)
	h.route(http.MethodPost, api.PathAdminLogout, "logout", func(ctx context.Context, _ *http.Request, c call) (any, error) {
		return h.logout(c)
	})
	h.route(http.MethodGet, api.PathAdminWhoami, "whoami", func(ctx context.Context, _ *http.Request, c call) (any, error) {
		return h.whoami(c)
	})
	h.route(http.MethodGet, api.PathAdminBackup, "backup", h.audited("vault.backup", h.backup))
	h.route(http.MethodGet, api.PathAdminArchive, "archive", h.audited("vault.archive", h.archive))
	h.route(http.MethodGet, api.PathAdminAudit, "audit", func(ctx context.Context, r *http.Request, _ call) (any, error) {
		return h.audit(ctx, r)
	})
	h.route(http.MethodPost, api.PathAdminImport, "import", func(ctx context.Context, r *http.Request, c call) (any, error) {
		return h.importVault(ctx, r, c)
	})
	post(h, api.PathAdminVaultAdd, "vault.add", h.vaultAdd)
	post(h, api.PathAdminVaultUpdate, "vault.update", h.vaultUpdate)
	post(h, api.PathAdminVaultRemove, "vault.remove", h.vaultRemove)
	post(h, api.PathAdminUserAdd, "user.add", h.userAdd)
	post(h, api.PathAdminUserDisable, "user.disable", h.userSetDisabled(true))
	post(h, api.PathAdminUserEnable, "user.enable", h.userSetDisabled(false))
	post(h, api.PathAdminKeyAdd, "key.add", h.keyAdd)
	post(h, api.PathAdminKeyBind, "key.bind", h.keyBind(true))
	post(h, api.PathAdminKeyUnbind, "key.unbind", h.keyBind(false))
	post(h, api.PathAdminKeyScope, "key.scope", h.keyScope)
	post(h, api.PathAdminKeyRevoke, "key.revoke", h.keyRevoke)
	h.mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.fail(w, r, api.Errorf(api.CodeNotFound, "no such admin endpoint"), 0)
	}))
}

// call is the authenticated admin and where the request came from. sess is
// set when the caller authenticated with a session token.
type call struct {
	admin, source string
	sess          *callSession
}

type callSession struct {
	key, pwHash string
	expires     time.Time
	mustChange  bool
}

type endpoint func(ctx context.Context, r *http.Request, c call) (any, error)

// route registers an authenticated endpoint; other methods get a JSON 405.
func (h *handler) route(method, path, op string, fn endpoint) {
	h.mux.Handle(method+" "+path, h.authed(op, fn))
	h.mux.Handle(path, h.methodNotAllowed(op, method))
}

func (h *handler) methodNotAllowed(op, method string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if i := infoFrom(r.Context()); i != nil {
			i.op = op
		}
		w.Header().Set("Allow", method)
		h.fail(w, r, api.Errorf(api.CodeBadRequest, "method %s not allowed", r.Method), http.StatusMethodNotAllowed)
	})
}

// post registers a JSON POST endpoint whose request type is Req.
func post[Req any](h *handler, path, op string, fn func(ctx context.Context, c call, req Req) (any, error)) {
	h.route(http.MethodPost, path, op, func(ctx context.Context, r *http.Request, c call) (any, error) {
		var req Req
		dec := json.NewDecoder(io.LimitReader(r.Body, maxBody))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			return nil, api.Errorf(api.CodeBadRequest, "invalid JSON body: %v", err)
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			return nil, api.Errorf(api.CodeBadRequest, "invalid JSON body: trailing data")
		}
		return fn(ctx, c, req)
	})
}

// mayWhenMustChange are the only operations an account that must change its
// password may call.
var mayWhenMustChange = map[string]bool{"passwd": true, "whoami": true, "logout": true}

// authed verifies the credential first, then runs fn. A valid admin key or
// session always passes, even from an address that is blocked. Only failed
// attempts (a bad bearer token here, a bad login in login) count toward the
// per-address block, and only they are answered 429 while it lasts. The
// failures look alike to the client; the reason goes to the log and metrics.
func (h *handler) authed(op string, fn endpoint) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info := infoFrom(r.Context())
		info.op = op
		ip := clientIP(r)
		tok, hasToken := bearer(r)
		c, reason, ok := call{source: ip}, "unknown", false
		if hasToken {
			c, reason, ok = h.authenticate(tok, ip)
		}
		if !ok {
			h.d.Metrics.AdminAuthFailure()
			h.log.Warn("admin authentication failed", "reason", reason, "remote", ip)
			info.result = "unauthorized"
			// Only a wrong credential counts toward the block. A request that
			// carries none at all (any local process, or a web page reaching
			// the loopback port through a port-forward) must not be able to
			// lock the real admin out.
			if hasToken {
				wait, blocked := h.limiter.blocked(ip)
				if !blocked && h.limiter.fail(ip) {
					wait, blocked = blockFor, true
				}
				if blocked {
					h.rateLimited(w, info, wait)
					return
				}
			}
			w.Header().Set("WWW-Authenticate", "Bearer")
			h.writeErr(w, api.Errorf(api.CodeUnauthorized, "missing or invalid bearer token"), 0)
			return
		}
		info.admin = c.admin
		if c.sess != nil && c.sess.mustChange && !mayWhenMustChange[op] {
			h.fail(w, r, api.Errorf(api.CodePasswordChangeRequired, "this account must change its password first: run \"obs-cli admin passwd\""), 0)
			return
		}
		resp, err := fn(r.Context(), r, c)
		if err != nil {
			h.fail(w, r, err, 0)
			return
		}
		if d, ok := resp.(*download); ok {
			h.sendDownload(w, d, info, c.admin, r.URL.Query().Get("vault"))
			return
		}
		h.writeJSON(w, resp)
	})
}

func (h *handler) rateLimited(w http.ResponseWriter, info *reqInfo, wait time.Duration) {
	info.result = "rate_limited"
	w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
	h.writeErr(w, api.Errorf(api.CodeRateLimited, "too many failed authentication attempts"), 0)
}

// authenticate checks a bearer token: a session token against the live
// sessions and accounts, anything else against the admin keys.
func (h *handler) authenticate(tok, ip string) (call, string, bool) {
	if strings.HasPrefix(tok, SessionPrefix) {
		key, s, ok := h.sess.lookup(tok)
		if !ok {
			return call{}, "unknown", false
		}
		acct, found := h.account(s.name)
		if !found || (acct.PasswordBcrypt != s.pwHash && (s.pending == "" || acct.PasswordBcrypt != s.pending)) {
			// The account was removed or its password changed elsewhere.
			h.sess.drop(key)
			return call{}, "session_invalid", false
		}
		return call{admin: s.name, source: ip, sess: &callSession{key: key, pwHash: s.pwHash, expires: s.expires, mustChange: acct.MustChangePassword}}, "", true
	}
	if h.d.Admins == nil {
		return call{}, auth.ReasonUnknown, false
	}
	p, err := h.d.Admins().Verify(tok, h.now())
	if err != nil {
		return call{}, auth.FailureReason(err), false
	}
	return call{admin: p.Key, source: ip}, "", true
}

func (h *handler) account(name string) (catalog.AdminAccount, bool) {
	if h.d.Accounts == nil {
		return catalog.AdminAccount{}, false
	}
	for _, a := range h.d.Accounts() {
		if a.Name == name {
			return a, true
		}
	}
	return catalog.AdminAccount{}, false
}

func bearer(r *http.Request) (string, bool) {
	scheme, tok, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	tok = strings.TrimSpace(tok)
	return tok, tok != ""
}

func (h *handler) writeJSON(w http.ResponseWriter, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		h.writeErr(w, api.Errorf(api.CodeInternal, "encode response"), 0)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(buf.Bytes())
}

// fail records the result for metrics and writes the error envelope.
func (h *handler) fail(w http.ResponseWriter, r *http.Request, err error, status int) {
	e := api.AsError(err)
	if i := infoFrom(r.Context()); i != nil && i.result == "ok" {
		i.result = string(e.Code)
	}
	if e.Code == api.CodeInternal {
		h.log.Error("admin request failed", "err", e.Message)
	}
	h.writeErr(w, e, status)
}

func (h *handler) writeErr(w http.ResponseWriter, e *api.Error, status int) {
	if status == 0 {
		status = e.Code.HTTPStatus()
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(api.ErrorBody{Error: e})
}
