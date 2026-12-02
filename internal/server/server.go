// Package server is the HTTP front: routing for the REST API (pkg/api paths),
// the MCP mount, health and metrics endpoints, plus middleware for bearer
// auth, Host/Origin checks, auth-failure rate limiting, request logging and
// metrics.
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/metrics"
	"github.com/foolzzz/obs-srv/internal/service"
	"github.com/foolzzz/obs-srv/internal/vaults"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// MaxBodyBytes caps a JSON request body.
const MaxBodyBytes = 8 << 20

// Authenticator verifies a bearer token. The error is an *auth.Failure whose
// reason is logged and counted but never sent to the client.
type Authenticator interface {
	Authenticate(token string) (auth.Principal, error)
}

// Whoamier is implemented by a service.API that can describe the calling key;
// New mounts api.PathWhoami when svc has it.
type Whoamier interface {
	Whoami(ctx context.Context) (api.WhoamiResponse, error)
}

// Options configures the HTTP server.
type Options struct {
	Auth           Authenticator
	AllowedHosts   []string              // optional hardening; empty = any Host
	AllowedOrigins []string              // optional hardening; empty = any Origin
	MCP            http.Handler          // mounted at api.PathMCP behind auth; may be nil
	Ready          func() (bool, string) // /readyz; nil = always ready
	Version        string

	Metrics *metrics.Metrics // nil = a private instance is created
	Logger  *slog.Logger     // nil = slog.Default()
	Now     func() time.Time // clock for the auth rate limiter; nil = time.Now
}

type server struct {
	svc     service.API
	opts    Options
	metrics *metrics.Metrics
	log     *slog.Logger
	limiter *limiter
	hosts   hostSet
	origins map[string]bool
	anyOrig bool
}

// New returns the root handler.
func New(svc service.API, opts Options) http.Handler {
	s := &server{svc: svc, opts: opts, metrics: opts.Metrics, log: opts.Logger}
	if s.metrics == nil {
		s.metrics = metrics.New()
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	s.limiter = newLimiter(now)
	s.hosts = newHostSet(opts.AllowedHosts)
	s.origins = map[string]bool{}
	s.anyOrig = len(opts.AllowedOrigins) == 0
	for _, o := range opts.AllowedOrigins {
		if o == "*" {
			s.anyOrig = true
		}
		s.origins[normalizeOrigin(o)] = true
	}

	mux := http.NewServeMux()
	// route registers handler h for op under method+path, plus a fallback that
	// answers other methods with a JSON 405.
	route := func(method, path, op string, authed bool, h http.Handler) {
		if authed {
			h = s.authenticate(h)
		}
		h = withOp(op, h)
		mux.Handle(method+" "+path, h)
		mux.Handle(path, withOp(op, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Allow", method)
			writeError(w, s.log, api.Errorf(api.CodeBadRequest, "method %s not allowed", r.Method), http.StatusMethodNotAllowed)
		})))
	}

	route(http.MethodGet, api.PathStatus, "status", true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp, err := svc.Status(r.Context())
		s.respond(w, resp, err)
	}))
	if w, ok := svc.(Whoamier); ok {
		route(http.MethodGet, api.PathWhoami, "whoami", true, http.HandlerFunc(func(w2 http.ResponseWriter, r *http.Request) {
			resp, err := w.Whoami(r.Context())
			s.respond(w2, resp, err)
		}))
	}
	route(http.MethodPost, api.PathSearch, "search", true, jsonHandler(s, func(ctx context.Context, req api.SearchRequest) (api.SearchResponse, error) {
		resp, err := svc.Search(ctx, req)
		if err == nil {
			vaults.RecordSearch(ctx, "search", req.Query, resp.Total)
		}
		return resp, err
	}))
	route(http.MethodPost, api.PathGrep, "grep", true, jsonHandler(s, func(ctx context.Context, req api.GrepRequest) (api.GrepResponse, error) {
		resp, err := svc.Grep(ctx, req)
		if err == nil {
			vaults.RecordSearch(ctx, "grep", req.Pattern, len(resp.Matches))
		}
		return resp, err
	}))
	route(http.MethodPost, api.PathLs, "ls", true, jsonHandler(s, svc.Ls))
	route(http.MethodPost, api.PathRead, "read", true, jsonHandler(s, svc.Read))
	route(http.MethodPost, api.PathBacklinks, "backlinks", true, jsonHandler(s, svc.Backlinks))
	route(http.MethodPost, api.PathOutlinks, "outlinks", true, jsonHandler(s, svc.Outlinks))
	route(http.MethodPost, api.PathResolve, "resolve", true, jsonHandler(s, svc.Resolve))
	route(http.MethodPost, api.PathTags, "tags", true, jsonHandler(s, svc.Tags))
	route(http.MethodPost, api.PathLint, "lint", true, jsonHandler(s, svc.Lint))
	route(http.MethodPost, api.PathApply, "apply", true, jsonHandler(s, svc.Apply))
	route(http.MethodPost, api.PathOutline, "outline", true, jsonHandler(s, svc.Outline))
	route(http.MethodPost, api.PathAliases, "aliases", true, jsonHandler(s, svc.Aliases))
	route(http.MethodPost, api.PathOrphans, "orphans", true, jsonHandler(s, svc.Orphans))
	route(http.MethodPost, api.PathDeadends, "deadends", true, jsonHandler(s, svc.Deadends))
	route(http.MethodPost, api.PathFolders, "folders", true, jsonHandler(s, svc.Folders))
	route(http.MethodPost, api.PathProperties, "properties", true, jsonHandler(s, svc.Properties))
	route(http.MethodPost, api.PathTasks, "tasks", true, jsonHandler(s, svc.Tasks))
	route(http.MethodPost, api.PathHistory, "history", true, jsonHandler(s, svc.History))
	route(http.MethodPost, api.PathHistoryRead, "history_read", true, jsonHandler(s, svc.HistoryRead))
	route(http.MethodPost, api.PathHistoryDiff, "history_diff", true, jsonHandler(s, svc.HistoryDiff))
	route(http.MethodPost, api.PathWordCount, "wordcount", true, jsonHandler(s, svc.WordCount))
	route(http.MethodPost, api.PathTemplates, "templates", true, jsonHandler(s, svc.Templates))
	route(http.MethodPost, api.PathTemplateRead, "template_read", true, jsonHandler(s, svc.TemplateRead))
	route(http.MethodPost, api.PathDaily, "daily", true, jsonHandler(s, svc.Daily))
	route(http.MethodPost, api.PathBases, "bases", true, jsonHandler(s, svc.Bases))
	route(http.MethodPost, api.PathBaseViews, "base_views", true, jsonHandler(s, svc.BaseViews))
	route(http.MethodPost, api.PathBaseQuery, "base_query", true, jsonHandler(s, svc.BaseQuery))

	if opts.MCP != nil {
		mux.Handle(api.PathMCP, withOp("mcp", s.authenticate(opts.MCP)))
	}
	route(http.MethodGet, api.PathHealthz, "healthz", false, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.log, http.StatusOK, map[string]string{"status": "ok"})
	}))
	route(http.MethodGet, api.PathReadyz, "readyz", false, http.HandlerFunc(s.readyz))
	mux.Handle("/", withOp("unknown", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, s.log, api.Errorf(api.CodeNotFound, "no such route"), 0)
	})))

	return s.observe(s.recoverPanic(s.checkHostAndOrigin(mux)))
}

func (s *server) readyz(w http.ResponseWriter, r *http.Request) {
	ok, reason := true, ""
	if s.opts.Ready != nil {
		ok, reason = s.opts.Ready()
	}
	if ok {
		writeJSON(w, s.log, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	// Probes are unauthenticated, so the body must not name vaults; the
	// reason is in the log.
	s.log.Warn("not ready", "reason", reason)
	writeJSON(w, s.log, http.StatusServiceUnavailable, map[string]string{"status": "not_ready"})
}

// respond writes resp as JSON, or err as an error envelope.
func (s *server) respond(w http.ResponseWriter, resp any, err error) {
	if err != nil {
		writeError(w, s.log, err, 0)
		return
	}
	writeJSON(w, s.log, http.StatusOK, resp)
}

// jsonHandler adapts a typed service method: strict JSON in, JSON out.
func jsonHandler[Req, Resp any](s *server, fn func(context.Context, Req) (Resp, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req Req
		if err := decodeBody(w, r, &req); err != nil {
			writeError(w, s.log, err, 0)
			return
		}
		resp, err := fn(r.Context(), req)
		s.respond(w, resp, err)
	})
}

// decodeBody reads one JSON value of at most MaxBodyBytes into v, rejecting
// unknown fields and trailing data. An empty body leaves v at its zero value.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		// Anything after the first value, other than whitespace, is an error.
		if _, terr := dec.Token(); terr == nil {
			return api.Errorf(api.CodeBadRequest, "unexpected data after JSON body")
		} else if !errors.Is(terr, io.EOF) {
			err = terr
		}
	}
	if err == nil || errors.Is(err, io.EOF) {
		return nil
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return api.Errorf(api.CodeTooLarge, "request body exceeds %d bytes", MaxBodyBytes)
	}
	return api.Errorf(api.CodeBadRequest, "invalid JSON body: %v", err)
}

func writeJSON(w http.ResponseWriter, log *slog.Logger, status int, v any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		log.Error("encode response", "err", err.Error())
		status = http.StatusInternalServerError
		buf.Reset()
		buf.WriteString(`{"error":{"code":"internal","message":"internal error"}}` + "\n")
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// writeError sends the error envelope. status 0 derives the status from the
// error code. Errors that are not *api.Error are logged and masked.
func writeError(w http.ResponseWriter, log *slog.Logger, err error, status int) {
	var e *api.Error
	if !errors.As(err, &e) {
		log.Error("unclassified error", "err", err.Error())
		e = api.Errorf(api.CodeInternal, "internal error")
	}
	if status == 0 {
		status = e.Code.HTTPStatus()
	}
	writeJSON(w, log, status, api.ErrorBody{Error: e})
}
