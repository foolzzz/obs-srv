// Package mcpsrv exposes service.API as MCP tools over streamable HTTP.
// Tool names are "obs_" + operation (obs_search, obs_read, obs_apply, ...);
// tool inputs and outputs are the pkg/api request/response types.
package mcpsrv

import (
	"net/http"

	"github.com/foolzzz/obs-srv/internal/service"
)

// NewHandler returns the http.Handler mounted at api.PathMCP. The server
// wraps it with the same auth middleware as the REST API; tool handlers must
// see the authenticated caller via auth.FromContext.
func NewHandler(svc service.API, version string) http.Handler {
	panic("mcpsrv.NewHandler: not implemented")
}
