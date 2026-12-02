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

// Bootstrap prepares an opened catalog for use. Into an empty catalog it
// imports the seed file cfg.Seed, if it exists (with the audit trail of an
// earlier version kept in the seed's directory); a seed that fails any check
// makes Bootstrap fail, so the server never starts empty in its place. With
// initialAdmin (the server, with its admin listener on) it then creates the
// initial admin account when the catalog has no admin credential and never
// had one.
//
// The server and the local commands both run it, so whichever opens a new
// catalog first seeds it; the local commands pass initialAdmin false.
func Bootstrap(ctx context.Context, cfg *config.Config, cat *catalog.Catalog, log *slog.Logger, initialAdmin bool) error {
	path, err := catalog.FindSeed([]string{cfg.Seed})
	if err != nil {
		return err
	}
	snap, err := cat.Load(ctx)
	if err != nil {
		return err
	}
	switch {
	case snap.Empty() && path != "":
		if err := importSeed(ctx, cat, path, log); err != nil {
			return err
		}
	case snap.Empty():
		log.Info("empty catalog and no seed file: starting with no vaults", "catalog", cat.Path(), "seed", cfg.Seed)
	case path != "":
		noteSeedChange(ctx, cat, path, log)
	}
	if !initialAdmin {
		return nil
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
		log.Info("a seed file exists but the catalog was not empty, so it was not imported; change the catalog with obs-cli admin", "seed", path)
		return
	}
	log.Info("the seed file changed since it was imported; it is not read again, change the catalog with obs-cli admin", "seed", path)
}
