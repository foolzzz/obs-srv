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
	Space   string       // sent as HeaderSpace when set; see HeaderSpace for what an empty value means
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

// Whoami calls PathWhoami.
func (c *Client) Whoami(ctx context.Context) (WhoamiResponse, error) {
	var out WhoamiResponse
	err := c.do(ctx, http.MethodGet, PathWhoami, nil, &out)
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
// Outline calls PathOutline.
func (c *Client) Outline(ctx context.Context, req OutlineRequest) (OutlineResponse, error) {
	var out OutlineResponse
	err := c.do(ctx, http.MethodPost, PathOutline, req, &out)
	return out, err
}

// Aliases calls PathAliases.
func (c *Client) Aliases(ctx context.Context, req AliasesRequest) (AliasesResponse, error) {
	var out AliasesResponse
	err := c.do(ctx, http.MethodPost, PathAliases, req, &out)
	return out, err
}

// Orphans calls PathOrphans.
func (c *Client) Orphans(ctx context.Context, req GraphRequest) (PathsResponse, error) {
	var out PathsResponse
	err := c.do(ctx, http.MethodPost, PathOrphans, req, &out)
	return out, err
}

// Deadends calls PathDeadends.
func (c *Client) Deadends(ctx context.Context, req GraphRequest) (PathsResponse, error) {
	var out PathsResponse
	err := c.do(ctx, http.MethodPost, PathDeadends, req, &out)
	return out, err
}

// Folders calls PathFolders.
func (c *Client) Folders(ctx context.Context, req FoldersRequest) (FoldersResponse, error) {
	var out FoldersResponse
	err := c.do(ctx, http.MethodPost, PathFolders, req, &out)
	return out, err
}

// Properties calls PathProperties.
func (c *Client) Properties(ctx context.Context, req PropertiesRequest) (PropertiesResponse, error) {
	var out PropertiesResponse
	err := c.do(ctx, http.MethodPost, PathProperties, req, &out)
	return out, err
}

// Tasks calls PathTasks.
func (c *Client) Tasks(ctx context.Context, req TasksRequest) (TasksResponse, error) {
	var out TasksResponse
	err := c.do(ctx, http.MethodPost, PathTasks, req, &out)
	return out, err
}

// History calls PathHistory.
func (c *Client) History(ctx context.Context, req HistoryRequest) (HistoryResponse, error) {
	var out HistoryResponse
	err := c.do(ctx, http.MethodPost, PathHistory, req, &out)
	return out, err
}

// HistoryRead calls PathHistoryRead.
func (c *Client) HistoryRead(ctx context.Context, req HistoryReadRequest) (HistoryReadResponse, error) {
	var out HistoryReadResponse
	err := c.do(ctx, http.MethodPost, PathHistoryRead, req, &out)
	return out, err
}

// HistoryDiff calls PathHistoryDiff.
func (c *Client) HistoryDiff(ctx context.Context, req HistoryDiffRequest) (HistoryDiffResponse, error) {
	var out HistoryDiffResponse
	err := c.do(ctx, http.MethodPost, PathHistoryDiff, req, &out)
	return out, err
}

// WordCount calls PathWordCount.
func (c *Client) WordCount(ctx context.Context, req WordCountRequest) (WordCountResponse, error) {
	var out WordCountResponse
	err := c.do(ctx, http.MethodPost, PathWordCount, req, &out)
	return out, err
}

// Templates calls PathTemplates.
func (c *Client) Templates(ctx context.Context, req TemplatesRequest) (TemplatesResponse, error) {
	var out TemplatesResponse
	err := c.do(ctx, http.MethodPost, PathTemplates, req, &out)
	return out, err
}

// TemplateRead calls PathTemplateRead.
func (c *Client) TemplateRead(ctx context.Context, req TemplateReadRequest) (TemplateReadResponse, error) {
	var out TemplateReadResponse
	err := c.do(ctx, http.MethodPost, PathTemplateRead, req, &out)
	return out, err
}

// Daily calls PathDaily.
func (c *Client) Daily(ctx context.Context, req DailyRequest) (DailyResponse, error) {
	var out DailyResponse
	err := c.do(ctx, http.MethodPost, PathDaily, req, &out)
	return out, err
}

// Bases calls PathBases.
func (c *Client) Bases(ctx context.Context, req BasesRequest) (PathsResponse, error) {
	var out PathsResponse
	err := c.do(ctx, http.MethodPost, PathBases, req, &out)
	return out, err
}

// BaseViews calls PathBaseViews.
func (c *Client) BaseViews(ctx context.Context, req BaseViewsRequest) (BaseViewsResponse, error) {
	var out BaseViewsResponse
	err := c.do(ctx, http.MethodPost, PathBaseViews, req, &out)
	return out, err
}

// BaseQuery calls PathBaseQuery.
func (c *Client) BaseQuery(ctx context.Context, req BaseQueryRequest) (BaseQueryResponse, error) {
	var out BaseQueryResponse
	err := c.do(ctx, http.MethodPost, PathBaseQuery, req, &out)
	return out, err
}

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
	if c.Space != "" && path != PathWhoami {
		httpReq.Header.Set(HeaderSpace, c.Space)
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
