package main

import (
	"context"
	"flag"
)

// Read commands for Obsidian-parity data: outline, aliases, orphans,
// deadends, folders, properties, tasks.

func setupOutline(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("outline: not implemented yet")
	}
}

func setupAliases(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("aliases: not implemented yet")
	}
}

func setupOrphans(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("orphans: not implemented yet")
	}
}

func setupDeadends(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("deadends: not implemented yet")
	}
}

func setupFolders(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("folders: not implemented yet")
	}
}

func setupProperties(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("properties: not implemented yet")
	}
}

func setupTasks(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("tasks: not implemented yet")
	}
}
