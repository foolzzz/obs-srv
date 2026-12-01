package main

import (
	"context"
	"flag"
)

// Commands for Obsidian Bases: bases, base:views, base:query.

func setupBases(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("bases: not implemented yet")
	}
}

func setupBaseViews(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("base:views: not implemented yet")
	}
}

func setupBaseQuery(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("base:query: not implemented yet")
	}
}
