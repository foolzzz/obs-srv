package api

import (
	"context"
	"net/http"
)

// Client calls obs-srv over HTTP. Its method set matches service.API.
type Client struct {
	BaseURL string // e.g. "http://127.0.0.1:8080"
	Token   string
	HTTP    *http.Client
}

// Search calls PathSearch. Other methods follow the same pattern:
// Status, Grep, Ls, Read, Backlinks, Outlinks, Resolve, Tags, Lint, Apply.
func (c *Client) Search(ctx context.Context, req SearchRequest) (SearchResponse, error) {
	panic("Client.Search: not implemented")
}
