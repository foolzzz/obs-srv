package main

import (
	"context"
	"flag"
)

// Commands for prepend, word counts, templates and daily notes.

func setupPrepend(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("prepend: not implemented yet")
	}
}

func setupWordCount(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("wordcount: not implemented yet")
	}
}

func setupTemplates(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("templates: not implemented yet")
	}
}

func setupTemplateRead(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("template:read: not implemented yet")
	}
}

func setupCreate(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("create: not implemented yet")
	}
}

func setupDailyPath(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("daily:path: not implemented yet")
	}
}

func setupDailyRead(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("daily:read: not implemented yet")
	}
}

func setupDailyAppend(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("daily:append: not implemented yet")
	}
}

func setupDailyPrepend(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		return usageErrorf("daily:prepend: not implemented yet")
	}
}
