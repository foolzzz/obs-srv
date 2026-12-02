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
// The preparation runs on a dry run of the change, without SQLite's write
// lock, so other processes (a local admin-key revoke) are not held up by a
// long preparation; fn may therefore run more than once, with the same time,
// and must not depend on anything outside the transaction.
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

// maxPrepareRounds bounds how often a change is prepared again because
// another process committed while it was being prepared; the last round
// prepares under the write lock, so the change always finishes.
const maxPrepareRounds = 3

func (c *Catalog) change(ctx context.Context, a Actor, op, target string, fn func(*Tx) (any, error)) (*Snapshot, error) {
	if a.Name == "" || op == "" {
		return nil, fmt.Errorf("catalog: a change needs an actor and an op")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now().UTC()
	if c.applier == nil {
		w, err := c.write(ctx, a, op, target, fn, now)
		if err != nil {
			return nil, err
		}
		return c.commit(w, nil, w.next)
	}
	// Preparing can take long (a vault's index is built), so it runs
	// without SQLite's write lock, on the result of a dry run: the change is
	// computed in a transaction that is rolled back, prepared, then made
	// again for real. Same input, same time: the same snapshot, unless
	// another process committed in between; then it is prepared again.
	w, err := c.write(ctx, a, op, target, fn, now)
	if err != nil {
		return nil, err
	}
	w.release()
	next := w.next
	var pend Pending
	for round := 1; ; round++ {
		if pend, err = c.applier.Prepare(ctx, c.cur.Load(), next); err != nil {
			return nil, &ApplyError{Err: err}
		}
		if w, err = c.write(ctx, a, op, target, fn, now); err != nil {
			abort(pend)
			return nil, err
		}
		if w.next.Hash == next.Hash {
			// The prepared snapshot is the one that goes live: same content.
			return c.commit(w, pend, next)
		}
		abort(pend)
		pend = nil
		if round == maxPrepareRounds {
			// Keep the lock this time: nothing can change under it.
			if pend, err = c.applier.Prepare(ctx, c.cur.Load(), w.next); err != nil {
				w.release()
				return nil, &ApplyError{Err: err}
			}
			return c.commit(w, pend, w.next)
		}
		w.release()
		next = w.next
	}
}

func abort(p Pending) {
	if p != nil {
		p.Abort()
	}
}

// written is an open write transaction holding a change and its audit row.
type written struct {
	c    *Catalog
	tx   *sql.Tx
	next *Snapshot
	op   string
	a    Actor
	tgt  string
	done bool
}

// release rolls the transaction back and gives the writer lock up.
func (w *written) release() {
	if w.done {
		return
	}
	w.done = true
	_ = w.tx.Rollback()
	w.c.wmu.Unlock()
}

// write runs fn and inserts the audit row in a new IMMEDIATE transaction and
// reads the resulting snapshot. The transaction stays open (and c.wmu held)
// until commit or release; on error both are released.
func (c *Catalog) write(ctx context.Context, a Actor, op, target string, fn func(*Tx) (any, error), now time.Time) (*written, error) {
	c.wmu.Lock()
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		c.wmu.Unlock()
		return nil, fmt.Errorf("catalog: begin: %w", err)
	}
	w := &written{c: c, tx: tx, op: op, a: a, tgt: target}
	t := &Tx{c: c, tx: tx, ctx: ctx, now: now}
	detail, err := fn(t)
	if err == nil {
		err = insertAudit(ctx, tx, AuditEntry{Time: now, Actor: a.Name, Op: op, Target: target, Source: a.Source}, detail)
	}
	if err == nil {
		w.next, err = loadSnapshot(ctx, tx)
	}
	if err != nil {
		w.release()
		return nil, err
	}
	return w, nil
}

// commit commits w, makes applied (w's snapshot, or the prepared one with the
// same content) the applied snapshot and pend live. On a failed commit pend
// is aborted.
func (c *Catalog) commit(w *written, pend Pending, applied *Snapshot) (*Snapshot, error) {
	if commitHook != nil {
		if err := commitHook(); err != nil {
			w.release()
			abort(pend)
			return nil, fmt.Errorf("catalog: commit: %w", err)
		}
	}
	err := w.tx.Commit()
	w.done = true
	c.wmu.Unlock()
	if err != nil {
		abort(pend)
		return nil, fmt.Errorf("catalog: commit: %w", err)
	}
	c.cur.Store(applied)
	if pend != nil {
		pend.Commit()
	}
	c.log.Info("catalog change", "op", w.op, "target", w.tgt, "actor", w.a.Name, "source", w.a.Source)
	return applied, nil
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
	// In-process writers queue on wmu (fair) rather than on SQLite's busy
	// handler, which a busy writer next door can starve. A change being
	// prepared does not hold it.
	c.wmu.Lock()
	defer c.wmu.Unlock()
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
