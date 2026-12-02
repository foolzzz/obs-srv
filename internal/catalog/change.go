package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Applier makes snapshots live in the running server. Prepare does whatever
// can fail (create a vault directory, git init, build an index) without making
// anything live yet; the returned Pending then either becomes live (Commit) or
// is thrown away (Abort). prev is nil for the first snapshot.
type Applier interface {
	Prepare(ctx context.Context, prev, next *Snapshot) (Pending, error)
}

// Pending is a prepared snapshot.
type Pending interface {
	// Commit makes the snapshot live. It must not fail.
	Commit()
	// Abort releases what Prepare made. It must never remove data that was
	// there before Prepare.
	Abort()
}

// SetApplier sets the applier used by every later Change and Refresh. The
// new applier has applied nothing yet, so the applied snapshot is cleared:
// call Refresh afterwards to apply the current content for the first time.
func (c *Catalog) SetApplier(a Applier) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.applier = a
	c.cur.Store(nil)
}

// errNoChange makes Change roll back quietly: the operation found nothing to do.
var errNoChange = errors.New("catalog: no change")

// commitHook, when set by a test, runs right before COMMIT; an error makes the
// commit fail.
var commitHook func() error

// Change runs fn as one admin operation: op on target, by a. In one IMMEDIATE
// transaction it runs fn, inserts the audit row (with the detail fn returns,
// which must hold no secret) and reads the resulting snapshot; the applier
// prepares that snapshot; then the transaction commits and the snapshot
// becomes live. If fn, the audit insert, Prepare or the commit fails, nothing
// changes: the transaction is rolled back and what Prepare made is aborted.
//
// The operation is detached from ctx's cancellation: once started, it
// finishes or rolls back even when the caller goes away.
func (c *Catalog) Change(ctx context.Context, a Actor, op, target string, fn func(*Tx) (detail any, err error)) (*Snapshot, error) {
	start := time.Now()
	next, err := c.change(context.WithoutCancel(ctx), a, op, target, fn)
	if c.hooks.Change != nil && !errors.Is(err, errNoChange) {
		c.hooks.Change(op, resultOf(err), time.Since(start))
	}
	return next, err
}

func resultOf(err error) string {
	var ae *ApplyError
	switch {
	case err == nil:
		return "ok"
	case KindOf(err) != "":
		return string(KindOf(err))
	case errors.As(err, &ae):
		return "apply_error"
	}
	return "error"
}

func (c *Catalog) change(ctx context.Context, a Actor, op, target string, fn func(*Tx) (any, error)) (*Snapshot, error) {
	if a.Name == "" || op == "" {
		return nil, fmt.Errorf("catalog: a change needs an actor and an op")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("catalog: begin: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	t := &Tx{c: c, tx: tx, ctx: ctx, now: c.now().UTC()}
	detail, err := fn(t)
	if err != nil {
		return nil, err
	}
	if err := insertAudit(ctx, tx, AuditEntry{Time: t.now, Actor: a.Name, Op: op, Target: target, Source: a.Source}, detail); err != nil {
		return nil, err
	}
	next, err := loadSnapshot(ctx, tx)
	if err != nil {
		return nil, err
	}
	var pend Pending
	if c.applier != nil {
		if pend, err = c.applier.Prepare(ctx, c.cur.Load(), next); err != nil {
			return nil, &ApplyError{Err: err}
		}
	}
	if commitHook != nil {
		if err := commitHook(); err != nil {
			if pend != nil {
				pend.Abort()
			}
			return nil, fmt.Errorf("catalog: commit: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		if pend != nil {
			pend.Abort()
		}
		return nil, fmt.Errorf("catalog: commit: %w", err)
	}
	committed = true
	c.cur.Store(next)
	if pend != nil {
		pend.Commit()
	}
	c.log.Info("catalog change", "op", op, "target", target, "actor", a.Name, "source", a.Source)
	return next, nil
}

// insertAudit writes one audit row. detail is encoded as a JSON object (nil
// gives "{}").
func insertAudit(ctx context.Context, tx *sql.Tx, e AuditEntry, detail any) error {
	raw := "{}"
	switch d := detail.(type) {
	case nil:
	case json.RawMessage:
		raw = string(d)
	default:
		b, err := json.Marshal(d)
		if err != nil {
			return fmt.Errorf("catalog: audit detail: %w", err)
		}
		raw = string(b)
	}
	if !strings.HasPrefix(raw, "{") {
		return fmt.Errorf("catalog: audit detail must be a JSON object")
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO audit (time, actor, op, target, source, detail) VALUES (?, ?, ?, ?, ?, ?)`,
		fmtTime(e.Time), e.Actor, e.Op, e.Target, e.Source, raw)
	if err != nil {
		return fmt.Errorf("catalog: write audit: %w", err)
	}
	return nil
}

// Record writes an audit row for an operation that changes nothing in the
// catalog (a backup, a login). It is its own transaction.
func (c *Catalog) Record(ctx context.Context, a Actor, op, target string, detail any) error {
	if a.Name == "" || op == "" {
		return fmt.Errorf("catalog: an audit row needs an actor and an op")
	}
	ctx = context.WithoutCancel(ctx)
	// In-process writers queue on mu (fair) rather than on SQLite's busy
	// handler, which a busy writer next door can starve.
	c.mu.Lock()
	defer c.mu.Unlock()
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("catalog: begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // after Commit this is a no-op
	if err := insertAudit(ctx, tx, AuditEntry{Time: c.now(), Actor: a.Name, Op: op, Target: target, Source: a.Source}, detail); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("catalog: commit audit: %w", err)
	}
	return nil
}

// MaxAuditPage is the most rows ListAudit returns at once.
const MaxAuditPage = 1000

// ListAudit returns up to limit audit rows, newest first. before > 0 starts
// below that row id (paging).
func (c *Catalog) ListAudit(ctx context.Context, limit int, before int64) ([]AuditEntry, error) {
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, MaxAuditPage)
	q := `SELECT id, time, actor, op, target, source, detail FROM audit ORDER BY id DESC LIMIT ?`
	args := []any{limit}
	if before > 0 {
		q = `SELECT id, time, actor, op, target, source, detail FROM audit WHERE id < ? ORDER BY id DESC LIMIT ?`
		args = []any{before, limit}
	}
	rows, err := c.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("catalog: read audit: %w", err)
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		var ts string
		if err := rows.Scan(&e.ID, &ts, &e.Actor, &e.Op, &e.Target, &e.Source, &e.Detail); err != nil {
			return nil, fmt.Errorf("catalog: read audit: %w", err)
		}
		if e.Time, err = parseTime(ts); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("catalog: read audit: %w", err)
	}
	return out, nil
}

// Refresh reads the catalog and, when it differs from the applied snapshot
// (or nothing was applied yet), prepares and applies it. It reports whether
// a new snapshot went live. On error the applied snapshot stays.
func (c *Catalog) Refresh(ctx context.Context) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	next, err := c.Load(ctx)
	if err != nil {
		c.refreshed("error")
		return false, err
	}
	prev := c.cur.Load()
	if prev != nil && prev.Hash == next.Hash {
		return false, nil
	}
	if c.applier != nil {
		pend, err := c.applier.Prepare(ctx, prev, next)
		if err != nil {
			c.refreshed("error")
			return false, &ApplyError{Err: err}
		}
		c.cur.Store(next)
		if pend != nil {
			pend.Commit()
		}
	} else {
		c.cur.Store(next)
	}
	c.refreshed("ok")
	return true, nil
}

func (c *Catalog) refreshed(result string) {
	if c.hooks.Refresh != nil {
		c.hooks.Refresh(result)
	}
}
