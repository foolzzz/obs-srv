package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	defaultClientTimeout = 30 * time.Second
	maxErrorBody         = 1 << 20  // cap on error bodies kept for messages
	maxResponseBody      = 64 << 20 // sanity cap on any response
)

// Client calls obs-srv over HTTP. Its method set matches service.API.
type Client struct {
	BaseURL string // e.g. "http://127.0.0.1:8080"
	Token   string
	HTTP    *http.Client // nil = a client with a 30s timeout
}

var defaultHTTPClient = &http.Client{Timeout: defaultClientTimeout}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return defaultHTTPClient
}

// Status calls PathStatus.
func (c *Client) Status(ctx context.Context) (StatusResponse, error) {
	var out StatusResponse
	err := c.do(ctx, http.MethodGet, PathStatus, nil, &out)
	return out, err
}

// Search calls PathSearch.
func (c *Client) Search(ctx context.Context, req SearchRequest) (SearchResponse, error) {
	var out SearchResponse
	err := c.do(ctx, http.MethodPost, PathSearch, req, &out)
	return out, err
}

// Grep calls PathGrep.
func (c *Client) Grep(ctx context.Context, req GrepRequest) (GrepResponse, error) {
	var out GrepResponse
	err := c.do(ctx, http.MethodPost, PathGrep, req, &out)
	return out, err
}

// Ls calls PathLs.
func (c *Client) Ls(ctx context.Context, req LsRequest) (LsResponse, error) {
	var out LsResponse
	err := c.do(ctx, http.MethodPost, PathLs, req, &out)
	return out, err
}

// Read calls PathRead.
func (c *Client) Read(ctx context.Context, req ReadRequest) (ReadResponse, error) {
	var out ReadResponse
	err := c.do(ctx, http.MethodPost, PathRead, req, &out)
	return out, err
}

// Backlinks calls PathBacklinks.
func (c *Client) Backlinks(ctx context.Context, req LinksRequest) (LinksResponse, error) {
	var out LinksResponse
	err := c.do(ctx, http.MethodPost, PathBacklinks, req, &out)
	return out, err
}

// Outlinks calls PathOutlinks.
func (c *Client) Outlinks(ctx context.Context, req LinksRequest) (LinksResponse, error) {
	var out LinksResponse
	err := c.do(ctx, http.MethodPost, PathOutlinks, req, &out)
	return out, err
}

// Resolve calls PathResolve.
func (c *Client) Resolve(ctx context.Context, req ResolveRequest) (ResolveResponse, error) {
	var out ResolveResponse
	err := c.do(ctx, http.MethodPost, PathResolve, req, &out)
	return out, err
}

// Tags calls PathTags.
func (c *Client) Tags(ctx context.Context, req TagsRequest) (TagsResponse, error) {
	var out TagsResponse
	err := c.do(ctx, http.MethodPost, PathTags, req, &out)
	return out, err
}

// Lint calls PathLint.
func (c *Client) Lint(ctx context.Context, req LintRequest) (LintResponse, error) {
	var out LintResponse
	err := c.do(ctx, http.MethodPost, PathLint, req, &out)
	return out, err
}

// Apply calls PathApply.
func (c *Client) Apply(ctx context.Context, req ApplyRequest) (ApplyResponse, error) {
	var out ApplyResponse
	err := c.do(ctx, http.MethodPost, PathApply, req, &out)
	return out, err
}

// do sends one request. Non-2xx responses become *Error.
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		body = bytes.NewReader(b)
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, body)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	httpReq.Header.Set("Accept", "application/json")
	if in != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.httpClient().Do(httpReq)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return decodeError(resp.StatusCode, raw)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBody)).Decode(out); err != nil {
		return fmt.Errorf("decode %s response: %w", path, err)
	}
	return nil
}

// decodeError returns the server's error envelope, or an *Error derived from
// the HTTP status when the body is not an envelope (e.g. a proxy error page).
func decodeError(status int, raw []byte) *Error {
	var env ErrorBody
	if json.Unmarshal(raw, &env) == nil && env.Error != nil && env.Error.Code != "" {
		return env.Error
	}
	msg := strings.TrimSpace(string(raw))
	if len(msg) > 200 {
		msg = msg[:200] + "..."
	}
	if msg == "" {
		msg = http.StatusText(status)
	} else {
		msg = fmt.Sprintf("%s: %s", http.StatusText(status), msg)
	}
	return &Error{Code: codeFromStatus(status), Message: msg}
}

func codeFromStatus(status int) ErrorCode {
	switch status {
	case http.StatusBadRequest:
		return CodeBadRequest
	case http.StatusUnauthorized:
		return CodeUnauthorized
	case http.StatusForbidden:
		return CodeForbidden
	case http.StatusNotFound:
		return CodeNotFound
	case http.StatusConflict:
		return CodeConflict
	case http.StatusRequestEntityTooLarge:
		return CodeTooLarge
	case http.StatusTooManyRequests:
		return CodeRateLimited
	case http.StatusServiceUnavailable:
		return CodeNotReady
	default:
		return CodeInternal
	}
}
