package service

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/internal/vault"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// scanAfterApplyTimeout bounds the synchronous rescan that follows a write.
const scanAfterApplyTimeout = 30 * time.Second

// checkApply validates every op and returns a copy of req with clean paths.
// The space write policy is enforced on both ends of a move. A rejected op is
// reported to onDeny with the space, op and a short reason. A write scope in
// ctx (the key's allowed spaces) is checked first, on both ends of a move.
func (s *Service) checkApply(ctx context.Context, req api.ApplyRequest, onDeny func(space, op, reason string)) (api.ApplyRequest, error) {
	if len(req.Ops) == 0 {
		return req, api.Errorf(api.CodeBadRequest, "ops must not be empty")
	}
	if len(req.Ops) > maxApplyOps {
		return req, api.Errorf(api.CodeBadRequest, "at most %d ops per request", maxApplyOps)
	}
	scope, limited := auth.WriteScopeFrom(ctx)
	out := req
	out.Ops = make([]api.Op, len(req.Ops))
	for i, op := range req.Ops {
		switch op.Op {
		case api.OpWrite, api.OpEdit, api.OpAppend, api.OpPrepend, api.OpMove, api.OpRemove,
			api.OpPropSet, api.OpPropRemove, api.OpTask:
		default:
			return req, api.Errorf(api.CodeBadRequest, "ops[%d]: unknown op %q", i, op.Op)
		}
		check := func(raw string) (string, error) {
			p, err := vault.CleanPath(raw)
			if err != nil {
				onDeny("", op.Op, "path")
				return "", err
			}
			if z := s.Spaces.Of(p); limited && !slices.Contains(scope, z.Name) {
				onDeny(z.Name, op.Op, "key_scope")
				allowed := "nothing (read-only)"
				if len(scope) > 0 {
					allowed = strings.Join(scope, ", ")
				}
				return "", api.Errorf(api.CodeForbidden, "this key may not write space %q; it may write: %s", z.Name, allowed)
			}
			if err := s.Spaces.CheckWrite(p, req.Flags); err != nil {
				onDeny(s.Spaces.Of(p).Name, op.Op, "space_policy")
				return "", err
			}
			return p, nil
		}
		var err error
		if op.Path, err = check(op.Path); err != nil {
			return req, err
		}
		if op.Op == api.OpMove {
			if op.To == "" {
				return req, api.Errorf(api.CodeBadRequest, "ops[%d]: mv needs a destination", i)
			}
			if op.To, err = check(op.To); err != nil {
				return req, err
			}
		}
		out.Ops[i] = op
	}
	return out, nil
}

// touchedPaths lists every path a successful Apply may have created, changed
// or removed: op sources and targets, result paths and link-rewritten notes.
func touchedPaths(req api.ApplyRequest, resp api.ApplyResponse) []string {
	var out []string
	for _, op := range req.Ops {
		out = append(out, op.Path, op.To)
	}
	for _, r := range resp.Results {
		out = append(out, r.Path)
	}
	return append(out, resp.Rewritten...)
}

// Apply validates a batch against the space rules, hands it to the store and
// rescans the vault before returning so the caller's next read sees it.
func (s *Service) Apply(ctx context.Context, req api.ApplyRequest) (api.ApplyResponse, error) {
	c, _, err := s.begin(ctx)
	if err != nil {
		return api.ApplyResponse{}, err
	}
	if s.ReadOnly {
		return api.ApplyResponse{}, api.Errorf(api.CodeReadOnly, "server is in read-only mode")
	}
	checked, err := s.checkApply(ctx, req, func(space, op, reason string) {
		s.Metrics.Denied(c.Name, space, op, reason)
	})
	if err != nil {
		return api.ApplyResponse{}, err
	}
	resp, err := s.Store.Apply(gitx.WithKey(ctx, c.Key), c.Name, checked)
	if err != nil {
		result := "error"
		if api.IsCode(err, api.CodeConflict) {
			result = "conflict"
		}
		for _, op := range checked.Ops {
			s.Metrics.Write(c.Name, op.Op, result)
		}
		return api.ApplyResponse{}, s.fail("apply", err)
	}
	for _, op := range checked.Ops {
		s.Metrics.Write(c.Name, op.Op, "ok")
	}
	// The write is already durable; a failed rescan is repaired by the
	// background loop, so it must not turn a success into an error.
	scanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), scanAfterApplyTimeout)
	defer cancel()
	scanStart := time.Now()
	if _, err := s.Index.Refresh(scanCtx, touchedPaths(checked, resp)); err != nil {
		s.log.Warn("rescan after apply failed", "err", err.Error())
	}
	scanDur := time.Since(scanStart)
	s.Metrics.WritePhase("index_scan", scanDur.Seconds())
	s.log.Debug("write index scan", "caller", c.Name, "index_scan_ms", float64(scanDur.Microseconds())/1000)
	return resp, nil
}
