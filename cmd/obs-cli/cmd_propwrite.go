package main

import (
	"context"
	"flag"
)

// Write commands for frontmatter properties and task status.

func setupPropertySet(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("property:set: not implemented yet")
	}
}

func setupPropertyRemove(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("property:remove: not implemented yet")
	}
}

func setupTask(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("task: not implemented yet")
	}
}
