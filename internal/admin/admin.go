// Package admin is the admin interface: a small JSON API, served on its own
// loopback listener, that edits the config file (spaces, users, API keys) and
// applies the change to the running server before it returns.
//
// Admin keys live in the config file's "admins" list. They authenticate here
// and nowhere else, and this package has no way to read or change them: edits
// go through config.Config.Edit, which rewrites only callers, users and spaces.
package admin

import (
	"bytes"
	"context"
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
	// Config is the startup configuration; its ConfigFile is the file edited.
	Config *config.Config
	// Reload applies the config file to the running server now and returns
	// the validation or startup error of the new content.
	Reload func() error
	// Admins returns the current admin key registry (it changes on reload).
	Admins func() *auth.Registry
	// Space returns what a backup needs of the running space name; nil or
	// ok=false means no such space.
	Space func(name string) (SpaceData, bool)
	// History records one commit per change; nil = NewHistory(Config.ConfigFile).
	History *History
	Metrics *metrics.Metrics
	Logger  *slog.Logger
	Now     func() time.Time // nil = time.Now
}

type handler struct {
	d       Deps
	log     *slog.Logger
	now     func() time.Time
	hist    *History
	snapMu  sync.Mutex
	snaps   map[string]int // running backups and archives per space
	limiter *limiter
	mux     *http.ServeMux
}

// New returns the admin handler.
func New(d Deps) http.Handler {
	h := &handler{d: d, log: d.Logger, now: d.Now, hist: d.History}
	if h.log == nil {
		h.log = slog.Default()
	}
	if h.now == nil {
		h.now = time.Now
	}
	if h.hist == nil {
		h.hist = NewHistory(d.Config.ConfigFile)
	}
	h.snaps = map[string]int{}
	sweepSnapshots(h.log)
	h.limiter = newLimiter(h.now)
	h.mux = http.NewServeMux()
	h.routes()
	return h
}

// reqInfo is filled in by the handlers for the access log and metrics.
type reqInfo struct {
	op, admin, result string
	w                 http.ResponseWriter // for handlers that tune the connection (downloads)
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
	if e := h.checkOrigin(r); e != nil {
		h.fail(sw, r, e, 0)
	} else {
		h.mux.ServeHTTP(sw, r)
	}
	if sw.status == 0 {
		sw.status = http.StatusOK
	}
	h.d.Metrics.AdminRequest(info.op, info.result)
	// Never the body, the query string or the Authorization header.
	h.log.Info("admin request", "op", info.op, "admin", info.admin, "method", r.Method,
		"status", sw.status, "result", info.result, "duration_ms", float64(h.now().Sub(start).Microseconds())/1000, "remote", clientIP(r))
}

// checkOrigin allows loopback Host names only (against DNS rebinding) and no
// Origin header at all: browsers have no business here.
func (h *handler) checkOrigin(r *http.Request) *api.Error {
	if !loopbackHost(r.Host) {
		return api.Errorf(api.CodeForbidden, "host not allowed")
	}
	if r.Header.Get("Origin") != "" {
		return api.Errorf(api.CodeForbidden, "origin not allowed")
	}
	return nil
}

func loopbackHost(hostport string) bool {
	host := strings.ToLower(strings.TrimSpace(hostport))
	if hh, _, err := net.SplitHostPort(host); err == nil {
		host = hh
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (h *handler) routes() {
	h.route(http.MethodGet, api.PathAdminSpaces, "space.list", func(ctx context.Context, _ *http.Request, _ call) (any, error) { return h.spaces() })
	h.route(http.MethodGet, api.PathAdminUsers, "user.list", func(ctx context.Context, _ *http.Request, _ call) (any, error) { return h.users() })
	h.route(http.MethodGet, api.PathAdminKeys, "key.list", func(ctx context.Context, _ *http.Request, _ call) (any, error) { return h.keys() })
	h.route(http.MethodGet, api.PathAdminWhoami, "whoami", func(ctx context.Context, _ *http.Request, c call) (any, error) {
		return h.whoami(c)
	})
	h.route(http.MethodGet, api.PathAdminBackup, "backup", h.audited("space.backup", h.backup))
	h.route(http.MethodGet, api.PathAdminArchive, "archive", h.audited("space.archive", h.archive))
	h.route(http.MethodGet, api.PathAdminAudit, "audit", func(ctx context.Context, r *http.Request, _ call) (any, error) {
		return h.audit(ctx, r)
	})
	post(h, api.PathAdminSpaceAdd, "space.add", h.spaceAdd)
	post(h, api.PathAdminSpaceUpdate, "space.update", h.spaceUpdate)
	post(h, api.PathAdminSpaceRemove, "space.remove", h.spaceRemove)
	post(h, api.PathAdminUserAdd, "user.add", h.userAdd)
	post(h, api.PathAdminUserDisable, "user.disable", h.userSetDisabled(true))
	post(h, api.PathAdminUserEnable, "user.enable", h.userSetDisabled(false))
	post(h, api.PathAdminKeyAdd, "key.add", h.keyAdd)
	post(h, api.PathAdminKeyBind, "key.bind", h.keyBind(true))
	post(h, api.PathAdminKeyUnbind, "key.unbind", h.keyBind(false))
	post(h, api.PathAdminKeyRevoke, "key.revoke", h.keyRevoke)
	h.mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.fail(w, r, api.Errorf(api.CodeNotFound, "no such admin endpoint"), 0)
	}))
}

// call is the authenticated admin and where the request came from.
type call struct{ admin, source string }

type endpoint func(ctx context.Context, r *http.Request, c call) (any, error)

// route registers an authenticated endpoint; other methods get a JSON 405.
func (h *handler) route(method, path, op string, fn endpoint) {
	h.mux.Handle(method+" "+path, h.authed(op, fn))
	h.mux.Handle(path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if i := infoFrom(r.Context()); i != nil {
			i.op = op
		}
		w.Header().Set("Allow", method)
		h.fail(w, r, api.Errorf(api.CodeBadRequest, "method %s not allowed", r.Method), http.StatusMethodNotAllowed)
	}))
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

// authed checks the admin key (failures are rate limited per source address
// and look alike to the client; the reason goes to the log and metrics) and
// then runs fn.
func (h *handler) authed(op string, fn endpoint) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info := infoFrom(r.Context())
		info.op = op
		ip := clientIP(r)
		if wait, blocked := h.limiter.blocked(ip); blocked {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
			info.result = "rate_limited"
			h.writeErr(w, api.Errorf(api.CodeRateLimited, "too many failed authentication attempts"), 0)
			return
		}
		var p auth.Principal
		var err error = &auth.Failure{Reason: auth.ReasonUnknown}
		tok, hasToken := bearer(r)
		if hasToken && h.d.Admins != nil {
			p, err = h.d.Admins().Verify(tok, h.now())
		}
		if err != nil {
			reason := auth.FailureReason(err)
			h.d.Metrics.AdminAuthFailure()
			h.log.Warn("admin authentication failed", "reason", reason, "remote", ip)
			info.result = "unauthorized"
			// Only a wrong key counts toward the block. A request that carries
			// no credential at all (any local process, or a web page reaching
			// the loopback port through a port-forward) must not be able to
			// lock the real admin out.
			if hasToken && h.limiter.fail(ip) {
				info.result = "rate_limited"
				w.Header().Set("Retry-After", strconv.Itoa(int(blockFor.Seconds())))
				h.writeErr(w, api.Errorf(api.CodeRateLimited, "too many failed authentication attempts"), 0)
				return
			}
			w.Header().Set("WWW-Authenticate", "Bearer")
			h.writeErr(w, api.Errorf(api.CodeUnauthorized, "missing or invalid bearer token"), 0)
			return
		}
		info.admin = p.Key
		resp, err := fn(r.Context(), r, call{admin: p.Key, source: ip})
		if err != nil {
			h.fail(w, r, err, 0)
			return
		}
		if d, ok := resp.(*download); ok {
			h.sendDownload(w, d, info, p.Key, r.URL.Query().Get("space"))
			return
		}
		h.writeJSON(w, resp)
	})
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
