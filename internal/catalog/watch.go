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

// Watch notices commits made by other connections (the local obs-srv
// commands, another process) and refreshes: every interval it reads PRAGMA
// data_version on a connection of its own, and when the value changed, or the
// last refresh failed, it calls Refresh. A refresh whose content equals the
// applied snapshot (this process's own commits) does nothing. Watch returns
// when ctx ends.
func (c *Catalog) Watch(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		interval = DefaultWatchInterval
	}
	conn, err := c.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("catalog: watch: %w", err)
	}
	defer conn.Close()
	last, err := dataVersion(ctx, conn)
	if err != nil {
		return err
	}
	retry := false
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
			if ctx.Err() != nil {
				return nil
			}
			c.log.Error("catalog watch: read data_version failed", "err", err.Error())
			continue
		}
		if v == last && !retry {
			continue
		}
		last = v
		changed, err := c.Refresh(ctx)
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return nil
			}
			retry = true
			c.log.Error("catalog changed by another process but could not be applied; keeping the running configuration and retrying", "err", err.Error())
		case changed:
			retry = false
			c.log.Info("catalog changed by another process; applied")
		default:
			retry = false
		}
	}
}

func dataVersion(ctx context.Context, conn *sql.Conn) (int64, error) {
	var v int64
	if err := conn.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&v); err != nil {
		return 0, fmt.Errorf("catalog: data_version: %w", err)
	}
	return v, nil
}
