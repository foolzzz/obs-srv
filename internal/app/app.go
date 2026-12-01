// Package app wires config, index, store, service and HTTP server together
// and runs the background loops (index scan, external-change commits).
package app

import (
	"context"

	"github.com/foolzzz/obs-srv/internal/config"
)

// Run starts obs-srv and blocks until ctx is cancelled, then shuts down
// gracefully.
func Run(ctx context.Context, cfg *config.Config, version string) error {
	panic("app.Run: not implemented")
}
