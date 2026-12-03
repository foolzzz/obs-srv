package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/vaults"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// Auth failure limiting: more than maxAuthFailures failures from one client
// address within authWindow blocks that address for authWindow.
const (
	maxAuthFailures = 10
	authWindow      = time.Minute
	maxTrackedIPs   = 10000
)

// reqInfo is filled in by inner handlers so the outermost middleware can log
// and count the request with its operation and caller.
type reqInfo struct {
	op     string
	caller string // user name
	key    string
	rec    vaults.Recorder // the vault the request ended up on
}

type infoKey struct{}

func infoFrom(ctx context.Context) *reqInfo {
	i, _ := ctx.Value(infoKey{}).(*reqInfo)
	return i
}

// withOp records the operation name for logging and metrics.
func withOp(op string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if i := infoFrom(r.Context()); i != nil {
			i.op = op
		}
		h.ServeHTTP(w, r)
	})
}

// statusWriter captures the response status. It forwards Flush and exposes the
// underlying writer so streaming (MCP) keeps working.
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

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

var validRequestID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// observe is the outermost middleware: request id, access log, metrics.
// It never logs bodies, URL query strings or the Authorization header. The one
// client-supplied text it logs is the query or pattern of a search or grep.
func (s *server) observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		id := r.Header.Get("X-Request-Id")
		if !validRequestID.MatchString(id) {
			id = newRequestID()
		}
		w.Header().Set("X-Request-Id", id)
		info := &reqInfo{op: "unknown", caller: "-"}
		sw := &statusWriter{ResponseWriter: w}
		ctx := context.WithValue(r.Context(), infoKey{}, info)
		next.ServeHTTP(sw, r.WithContext(vaults.WithRecorder(ctx, &info.rec)))
		if sw.status == 0 {
			sw.status = http.StatusOK
		}
		dur := time.Since(start)
		vault := info.rec.Vault()
		if vault == "" {
			vault = "-"
		}
		s.metrics.Request(info.op, info.caller, vault, strconv.Itoa(sw.status), dur.Seconds())
		logLine := func(op string, extra ...any) {
			s.log.Info("request", append([]any{
				"id", id, "user", info.caller, "key", info.key, "vault", vault, "op", op, "method", r.Method,
				"status", sw.status, "duration_ms", float64(dur.Microseconds()) / 1000, "remote", clientIP(r)}, extra...)...)
		}
		// Search-type calls add results and query; a failed call recorded nothing.
		// One MCP request can carry several tool calls (a JSON-RPC batch), so
		// each gets its own line, sharing the request id; op is then the tool's
		// operation (search, grep) instead of mcp.
		var searches []vaults.SearchEvent
		if sw.status/100 == 2 {
			searches = info.rec.Searches()
		}
		if len(searches) == 0 {
			logLine(info.op)
		}
		for _, e := range searches {
			s.metrics.Search(e.Op, info.caller, e.Results)
			logLine(e.Op, "results", e.Results, "query", e.Query)
		}
	})
}

// recoverPanic turns a handler panic into a 500 instead of a dropped connection.
func (s *server) recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				s.log.Error("panic in handler", "panic", v)
				writeError(w, s.log, api.Errorf(api.CodeInternal, "internal error"), 0)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// exemptFromHostCheck lists the endpoints probes and scrapers hit directly.
func exemptFromHostCheck(path string) bool {
	return path == api.PathHealthz || path == api.PathReadyz
}

// hostSet is the Host allow-list, compared without port and case-insensitively.
type hostSet struct {
	any   bool
	hosts map[string]bool
}

func newHostSet(allowed []string) hostSet {
	hs := hostSet{hosts: map[string]bool{}}
	if len(allowed) == 0 {
		hs.any = true // no allow-list configured: any Host is accepted
	}
	for _, h := range allowed {
		if h == "*" {
			hs.any = true
		}
		hs.hosts[stripPort(h)] = true
	}
	return hs
}

func (hs hostSet) allows(hostHeader string) bool {
	return hs.any || hs.hosts[stripPort(hostHeader)]
}

// stripPort lowercases a host[:port] value and drops the port and IPv6 brackets.
func stripPort(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if host, _, err := net.SplitHostPort(h); err == nil {
		return host
	}
	return strings.Trim(h, "[]")
}

func normalizeOrigin(o string) string {
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(o)), "/")
}

// checkHostAndOrigin defends against DNS rebinding and cross-site requests.
func (s *server) checkHostAndOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !exemptFromHostCheck(r.URL.Path) {
			if !s.hosts.allows(r.Host) {
				s.deny(w, r, api.Errorf(api.CodeForbidden, "host not allowed"))
				return
			}
			if o := r.Header.Get("Origin"); o != "" && !s.anyOrig && !s.origins[normalizeOrigin(o)] {
				s.deny(w, r, api.Errorf(api.CodeForbidden, "origin not allowed"))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) deny(w http.ResponseWriter, r *http.Request, e *api.Error) {
	writeError(w, s.log, e, 0)
}

// clientIP is the peer address; forwarded headers are deliberately ignored
// because any client can forge them.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// authenticate requires a valid bearer token and stores the key's identity and
// the requested vault (Obs-Vault header) in the request context. Failures look
// the same to the client whatever the reason; they are rate limited per client
// address, and the reason goes to the log and metrics only.
func (s *server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := clientIP(r)
		var p auth.Principal
		var authErr error = &auth.Failure{Reason: auth.ReasonUnknown}
		if tok, found := bearerToken(r); found && s.opts.Auth != nil {
			p, authErr = s.opts.Auth.Authenticate(tok)
		}
		if authErr != nil {
			reason := auth.FailureReason(authErr)
			s.metrics.AuthFailure(reason)
			s.log.Warn("authentication failed", "reason", reason, "remote", ip)
			// A valid key always passes, so a blocked address only affects
			// requests that fail: a web page cannot lock out other local clients.
			if wait, blocked := s.limiter.blocked(ip); blocked {
				w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
				writeError(w, s.log, api.Errorf(api.CodeRateLimited, "too many failed authentication attempts"), 0)
				return
			}
			if s.limiter.fail(ip) {
				w.Header().Set("Retry-After", strconv.Itoa(int(authWindow.Seconds())))
				writeError(w, s.log, api.Errorf(api.CodeRateLimited, "too many failed authentication attempts"), 0)
				return
			}
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, s.log, api.Errorf(api.CodeUnauthorized, "missing or invalid bearer token"), 0)
			return
		}
		ctx := auth.WithPrincipal(auth.WithCaller(r.Context(), p.Caller()), p)
		if r.URL.Path != api.PathWhoami { // whoami takes no vault
			name := r.Header.Get(api.HeaderVault)
			if name != "" && !api.ValidVaultName(name) {
				writeError(w, s.log, api.Errorf(api.CodeBadRequest, "invalid %s header", api.HeaderVault), 0)
				return
			}
			ctx = vaults.WithRequested(ctx, name)
		}
		if i := infoFrom(r.Context()); i != nil {
			i.caller, i.key = p.User, p.Key
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func bearerToken(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	scheme, tok, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	tok = strings.TrimSpace(tok)
	return tok, tok != ""
}

// limiter tracks authentication failures per client address.
type limiter struct {
	now       func() time.Time
	mu        sync.Mutex
	entries   map[string]*limitEntry
	lastSweep time.Time
}

type limitEntry struct {
	failures     []time.Time
	blockedUntil time.Time
}

func newLimiter(now func() time.Time) *limiter {
	return &limiter{now: now, entries: map[string]*limitEntry{}, lastSweep: now()}
}

// blocked reports whether ip is currently blocked and for how long.
func (l *limiter) blocked(ip string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[ip]
	if e == nil {
		return 0, false
	}
	if now := l.now(); now.Before(e.blockedUntil) {
		return e.blockedUntil.Sub(now), true
	}
	return 0, false
}

// fail records one failure and reports whether it tripped the block.
func (l *limiter) fail(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.sweep(now)
	e := l.entries[ip]
	if e == nil {
		if len(l.entries) >= maxTrackedIPs {
			return false
		}
		e = &limitEntry{}
		l.entries[ip] = e
	}
	cutoff := now.Add(-authWindow)
	kept := e.failures[:0]
	for _, t := range e.failures {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	e.failures = append(kept, now)
	if len(e.failures) > maxAuthFailures {
		e.blockedUntil = now.Add(authWindow)
		e.failures = e.failures[:0]
		return true
	}
	return false
}

// sweep drops entries with no recent failures and no active block.
func (l *limiter) sweep(now time.Time) {
	if now.Sub(l.lastSweep) < authWindow {
		return
	}
	l.lastSweep = now
	cutoff := now.Add(-authWindow)
	for ip, e := range l.entries {
		if now.Before(e.blockedUntil) {
			continue
		}
		if n := len(e.failures); n == 0 || !e.failures[n-1].After(cutoff) {
			delete(l.entries, ip)
		}
	}
}
