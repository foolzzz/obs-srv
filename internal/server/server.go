// Package server is the HTTP front: routing for the REST API (pkg/api paths),
// the MCP mount, health and metrics endpoints, plus middleware for bearer
// auth, Host/Origin checks, auth-failure rate limiting, request logging and
// metrics.
package server

import (
	"net/http"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/service"
)

// Options configures the HTTP server.
type Options struct {
	Verifier       *auth.Verifier
	AllowedHosts   []string
	AllowedOrigins []string
	MCP            http.Handler          // mounted at api.PathMCP behind auth; may be nil
	Ready          func() (bool, string) // /readyz
	Version        string
}

// New returns the root handler.
func New(svc service.API, opts Options) http.Handler {
	panic("server.New: not implemented")
}
