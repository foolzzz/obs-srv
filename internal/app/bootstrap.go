package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/foolzzz/obs-srv/internal/catalog"
	"github.com/foolzzz/obs-srv/internal/config"
)

// Bootstrap prepares an opened catalog for use.
//
// The server (server true) imports the seed file cfg.Seed, if it exists, into
// a new catalog (see catalog.Seedable), with the audit trail of an earlier
// version kept in the seed's directory. Its applier is set already, so the
// seeded vaults are prepared before the import commits; a seed that fails any
// check, or whose vaults cannot be served, makes Bootstrap fail and leaves the
// catalog new, so a corrected seed is taken at the next start. With
// initialAdmin (the admin listener is on) it then creates the initial admin
// account when the catalog has no admin credential and never had one.
//
// A local command (server false) does not import a seed: it refuses to run on
// a new catalog while a seed file is waiting, so the seed is not passed over
// and its vaults are checked by the server that imports them.
func Bootstrap(ctx context.Context, cfg *config.Config, cat *catalog.Catalog, log *slog.Logger, server, initialAdmin bool) error {
	path, err := catalog.FindSeed([]string{cfg.Seed})
	if err != nil {
		return err
	}
	seedable, err := cat.Seedable(ctx)
	if err != nil {
		return err
	}
	switch {
	case seedable && path != "" && !server:
		return fmt.Errorf("the catalog %s is new and the seed %s has not been imported yet; start the server first (it imports the seed), then run this command", cat.Path(), path)
	case seedable && path != "":
		if err := importSeed(ctx, cat, path, log); err != nil {
			return err
		}
	case seedable && server:
		log.Info("new catalog and no seed file: starting with no vaults", "catalog", cat.Path(), "seed", cfg.Seed)
	case path != "" && server:
		noteSeedChange(ctx, cat, path, log)
	}
	if !initialAdmin {
		return nil
	}
	// Hashing at cost 12 takes a moment: only for an account that is made.
	if need, err := cat.InitialAdminNeeded(ctx); err != nil || !need {
		return err
	}
	pw, err := config.NewInitialPassword()
	if err != nil {
		return err
	}
	hash, err := config.HashAdminPassword(pw)
	if err != nil {
		return err
	}
	created, err := cat.EnsureInitialAdmin(ctx, config.DefaultAdminName, pw, hash)
	switch {
	case err != nil:
		log.Error("could not create the initial admin account; the admin interface has no login until you create an admin key or reset an account password locally", "err", err.Error())
	case created:
		log.Info("created the admin account "+config.DefaultAdminName+" with a random initial password; read it from the file, log in with obs-cli admin login (it asks for a new password at once) and the file is deleted",
			"path", cat.InitialPasswordPath())
	}
	return nil
}

func importSeed(ctx context.Context, cat *catalog.Catalog, path string, log *slog.Logger) error {
	seed, err := catalog.ReadSeed(path)
	if err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	history, err := catalog.ConfigHistory(ctx, path)
	if err != nil {
		log.Warn("the audit trail of the seed's directory could not be read; importing the seed without it", "seed", path, "err", err.Error())
		history = nil
	}
	res, err := cat.Import(ctx, seed, history)
	if errors.Is(err, catalog.ErrNotEmpty) {
		return nil // another process seeded it first
	}
	if err != nil {
		return err
	}
	log.Info("catalog seeded; the seed file is not read again", "seed", path, "vaults", res.Vaults, "spaces", res.Spaces,
		"users", res.Users, "keys", res.Keys, "admin_keys", res.AdminKeys, "admin_accounts", res.AdminAccounts, "history", res.History)
	for _, st := range seed.Settings() {
		if os.Getenv(st.Env) == "" {
			log.Warn("the seed sets a process setting that is not imported; set the environment variable instead", "key", st.Key, "env", st.Env)
		}
	}
	return nil
}

// noteSeedChange logs that a seed file exists next to a catalog that is no
// longer empty, when it is not what was imported.
func noteSeedChange(ctx context.Context, cat *catalog.Catalog, path string, log *slog.Logger) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	sum := sha256.Sum256(raw)
	seeded, _, err := cat.SeedSHA256(ctx)
	if err != nil || seeded == hex.EncodeToString(sum[:]) {
		return
	}
	if seeded == "" {
		log.Info("a seed file exists but the catalog was not new, so it was not imported; change the catalog with obs-cli admin", "seed", path)
		return
	}
	log.Info("the seed file changed since it was imported; it is not read again, change the catalog with obs-cli admin", "seed", path)
}
