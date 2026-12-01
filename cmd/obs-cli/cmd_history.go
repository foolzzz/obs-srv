package main

import (
	"context"
	"flag"
)

// Git history commands: history, history:read, history:diff, restore.

func setupHistory(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("history: not implemented yet")
	}
}

func setupHistoryRead(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("history:read: not implemented yet")
	}
}

func setupHistoryDiff(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("history:diff: not implemented yet")
	}
}

func setupRestore(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("restore: not implemented yet")
	}
}
