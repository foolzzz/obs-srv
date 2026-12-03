package catalog

import (
	"context"
	"database/sql"
	"fmt"
)

// migrations are the schema changes in order; migrations[i] brings the schema
// from version i to i+1. They only go forward. Never edit a released entry:
// append a new one.
var migrations = []string{
	// 1: initial schema.
	`
CREATE TABLE schema_version (version INTEGER NOT NULL);
INSERT INTO schema_version (version) VALUES (0);

CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);

CREATE TABLE vaults (
  id          INTEGER PRIMARY KEY,
  name        TEXT NOT NULL UNIQUE,
  description TEXT NOT NULL DEFAULT '',
  dir         TEXT NOT NULL UNIQUE,
  created_at  TEXT NOT NULL,
  updated_at  TEXT NOT NULL
);

CREATE TABLE spaces (
  id              INTEGER PRIMARY KEY,
  vault_id        INTEGER NOT NULL REFERENCES vaults(id) ON DELETE CASCADE,
  name            TEXT NOT NULL,
  prefix          TEXT NOT NULL,
  write           TEXT NOT NULL CHECK (write IN ('allow', 'flag', 'registered', 'deny')),
  flag            TEXT NOT NULL DEFAULT '',
  registered      TEXT NOT NULL DEFAULT '[]',
  git             INTEGER NOT NULL CHECK (git IN (0, 1)),
  search_default  INTEGER NOT NULL CHECK (search_default IN (0, 1)),
  untrusted       INTEGER NOT NULL CHECK (untrusted IN (0, 1)),
  description     TEXT NOT NULL DEFAULT '',
  commit_prefix   TEXT NOT NULL DEFAULT '',
  required_fields TEXT NOT NULL DEFAULT '[]',
  stale_days      INTEGER NOT NULL DEFAULT 0 CHECK (stale_days >= 0),
  created_at      TEXT NOT NULL,
  updated_at      TEXT NOT NULL,
  UNIQUE (vault_id, name)
);
CREATE UNIQUE INDEX spaces_prefix ON spaces (vault_id, lower(prefix));

CREATE TABLE users (
  id         INTEGER PRIMARY KEY,
  name       TEXT NOT NULL UNIQUE,
  disabled   INTEGER NOT NULL DEFAULT 0 CHECK (disabled IN (0, 1)),
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE api_keys (
  id         INTEGER PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name       TEXT NOT NULL,
  sha256     TEXT NOT NULL UNIQUE CHECK (length(sha256) = 64 AND sha256 NOT GLOB '*[^0-9a-f]*'),
  expires_at TEXT,
  created_at TEXT NOT NULL,
  UNIQUE (user_id, name)
);

CREATE TABLE key_vaults (
  key_id   INTEGER NOT NULL REFERENCES api_keys(id) ON DELETE CASCADE,
  vault_id INTEGER NOT NULL REFERENCES vaults(id) ON DELETE RESTRICT,
  PRIMARY KEY (key_id, vault_id)
);
CREATE INDEX key_vaults_vault ON key_vaults (vault_id);

CREATE TABLE admin_keys (
  id         INTEGER PRIMARY KEY,
  name       TEXT NOT NULL UNIQUE,
  sha256     TEXT NOT NULL UNIQUE CHECK (length(sha256) = 64 AND sha256 NOT GLOB '*[^0-9a-f]*'),
  expires_at TEXT NOT NULL,
  created_at TEXT NOT NULL
);

CREATE TABLE admin_accounts (
  id                   INTEGER PRIMARY KEY,
  name                 TEXT NOT NULL UNIQUE,
  password_bcrypt      TEXT NOT NULL,
  must_change_password INTEGER NOT NULL DEFAULT 0 CHECK (must_change_password IN (0, 1)),
  created_at           TEXT NOT NULL,
  updated_at           TEXT NOT NULL
);

CREATE TABLE audit (
  id     INTEGER PRIMARY KEY AUTOINCREMENT,
  time   TEXT NOT NULL,
  actor  TEXT NOT NULL,
  op     TEXT NOT NULL,
  target TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT '{}'
);
`,
	// 2: per-key, per-vault write scope. NULL = unrestricted; otherwise a JSON
	// array of space names the key may write in that vault ([] = read-only).
	`ALTER TABLE key_vaults ADD COLUMN write_spaces TEXT CHECK (write_spaces IS NULL OR json_valid(write_spaces));`,
}

// SchemaVersion is the schema version this build writes.
func SchemaVersion() int { return len(migrations) }

// migrate applies the missing migrations in one IMMEDIATE transaction, so two
// processes opening a new catalog at once migrate it exactly once (Open also
// serialises them with a file lock).
func (c *Catalog) migrate(ctx context.Context) error {
	ctx = context.WithoutCancel(ctx)
	// A catalog that is up to date needs no write lock: a local command
	// opening it is not held up by the server's writes.
	if v, err := schemaVersion(ctx, c.db); err != nil {
		return err
	} else if v == len(migrations) {
		return nil
	} else if v > len(migrations) {
		return fmt.Errorf("catalog: %s has schema version %d, newer than this obs-srv knows (%d); it was written by a newer obs-srv", c.path, v, len(migrations))
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("catalog: begin migration: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // after Commit this is a no-op
	v, err := schemaVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v > len(migrations) {
		return fmt.Errorf("catalog: %s has schema version %d, newer than this obs-srv knows (%d); it was written by a newer obs-srv", c.path, v, len(migrations))
	}
	if v == len(migrations) {
		return nil
	}
	for i := v; i < len(migrations); i++ {
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			return fmt.Errorf("catalog: migration %d: %w", i+1, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE schema_version SET version = ?`, len(migrations)); err != nil {
		return fmt.Errorf("catalog: migration: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("catalog: commit migration: %w", err)
	}
	if v > 0 {
		c.log.Info("catalog schema migrated", "from", v, "to", len(migrations))
	}
	return nil
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// schemaVersion returns 0 for a new, empty file.
func schemaVersion(ctx context.Context, q querier) (int, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_version'`).Scan(&n); err != nil {
		return 0, fmt.Errorf("catalog: read schema version: %w", err)
	}
	if n == 0 {
		return 0, nil
	}
	var v int
	if err := q.QueryRowContext(ctx, `SELECT version FROM schema_version`).Scan(&v); err != nil {
		return 0, fmt.Errorf("catalog: read schema version: %w", err)
	}
	return v, nil
}
