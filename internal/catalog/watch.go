package catalog

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"time"
)

// DefaultWatchInterval is how often Watch looks for commits of other
// processes.
const DefaultWatchInterval = time.Second

var discardLogger = slog.New(slog.NewTextHandler(io.Discard, nil))

// maxWatchBackoff caps the wait before Watch tries again to get a connection.
const maxWatchBackoff = 30 * time.Second

// Watch notices commits made by other connections (the local obs-srv
// commands, another process) and refreshes: every interval it reads PRAGMA
// data_version on a connection of its own, and when the value changed, or the
// last refresh failed, it calls Refresh. It also refreshes once right after
// taking its first reading, so a commit that landed before it (between the
// startup Refresh and that reading) is not missed. A refresh whose content
// equals the applied snapshot (this process's own commits) does nothing.
// Failures (no connection, a failed read, a failed refresh) are counted as
// refresh errors and retried with backoff. Watch returns when ctx ends.
func (c *Catalog) Watch(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		interval = DefaultWatchInterval
	}
	backoff := interval
	for ctx.Err() == nil {
		started := time.Now()
		err := c.watch(ctx, interval)
		if ctx.Err() != nil {
			return nil
		}
		// A connection that worked for a while starts the backoff over.
		if time.Since(started) > maxWatchBackoff {
			backoff = interval
		}
		c.refreshed("error")
		c.log.Error("catalog watch failed; local changes are not picked up until it works again", "err", err.Error(), "retry_in", backoff.String())
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, maxWatchBackoff)
	}
	return nil
}

// watch runs one connection's worth of Watch. It returns on ctx's end (nil)
// or when the connection fails.
func (c *Catalog) watch(ctx context.Context, interval time.Duration) error {
	conn, err := c.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("catalog: watch: %w", err)
	}
	defer conn.Close()
	last, err := dataVersion(ctx, conn)
	if err != nil {
		return err
	}
	retry := !c.refreshNoted(ctx) // whatever landed before the baseline
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		v, err := dataVersion(ctx, conn)
		if err != nil {
			return err
		}
		if v == last && !retry {
			continue
		}
		last = v
		retry = !c.refreshNoted(ctx)
	}
}

// refreshNoted refreshes and logs the outcome; it reports success.
func (c *Catalog) refreshNoted(ctx context.Context) bool {
	changed, err := c.Refresh(ctx)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			c.log.Error("catalog changed by another process but could not be applied; keeping the running configuration and retrying", "err", err.Error())
		}
		return false
	case changed:
		c.log.Info("catalog changed by another process; applied")
	}
	return true
}

func dataVersion(ctx context.Context, conn *sql.Conn) (int64, error) {
	var v int64
	if err := conn.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&v); err != nil {
		return 0, fmt.Errorf("catalog: data_version: %w", err)
	}
	return v, nil
}
