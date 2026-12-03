package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

func (c *AdminClient) c() *Client { return &Client{BaseURL: c.BaseURL, Token: c.Token, HTTP: c.HTTP} }

// Vaults calls PathAdminVaults.
func (c *AdminClient) Vaults(ctx context.Context) (AdminVaultsResponse, error) {
	var out AdminVaultsResponse
	err := c.c().do(ctx, http.MethodGet, PathAdminVaults, nil, &out)
	return out, err
}

// VaultAdd calls PathAdminVaultAdd.
func (c *AdminClient) VaultAdd(ctx context.Context, req AdminVaultRequest) (AdminVault, error) {
	var out AdminVault
	err := c.c().do(ctx, http.MethodPost, PathAdminVaultAdd, req, &out)
	return out, err
}

// VaultUpdate calls PathAdminVaultUpdate.
func (c *AdminClient) VaultUpdate(ctx context.Context, req AdminVaultRequest) (AdminVault, error) {
	var out AdminVault
	err := c.c().do(ctx, http.MethodPost, PathAdminVaultUpdate, req, &out)
	return out, err
}

// VaultRemove calls PathAdminVaultRemove.
func (c *AdminClient) VaultRemove(ctx context.Context, req AdminVaultRemoveRequest) (AdminVaultRemoveResponse, error) {
	var out AdminVaultRemoveResponse
	err := c.c().do(ctx, http.MethodPost, PathAdminVaultRemove, req, &out)
	return out, err
}

// Users calls PathAdminUsers.
func (c *AdminClient) Users(ctx context.Context) (AdminUsersResponse, error) {
	var out AdminUsersResponse
	err := c.c().do(ctx, http.MethodGet, PathAdminUsers, nil, &out)
	return out, err
}

// UserAdd calls PathAdminUserAdd.
func (c *AdminClient) UserAdd(ctx context.Context, req AdminUserRequest) (AdminUser, error) {
	var out AdminUser
	err := c.c().do(ctx, http.MethodPost, PathAdminUserAdd, req, &out)
	return out, err
}

// UserDisable calls PathAdminUserDisable.
func (c *AdminClient) UserDisable(ctx context.Context, req AdminUserRequest) (AdminUser, error) {
	var out AdminUser
	err := c.c().do(ctx, http.MethodPost, PathAdminUserDisable, req, &out)
	return out, err
}

// UserEnable calls PathAdminUserEnable.
func (c *AdminClient) UserEnable(ctx context.Context, req AdminUserRequest) (AdminUser, error) {
	var out AdminUser
	err := c.c().do(ctx, http.MethodPost, PathAdminUserEnable, req, &out)
	return out, err
}

// Keys calls PathAdminKeys.
func (c *AdminClient) Keys(ctx context.Context) (AdminKeysResponse, error) {
	var out AdminKeysResponse
	err := c.c().do(ctx, http.MethodGet, PathAdminKeys, nil, &out)
	return out, err
}

// KeyAdd calls PathAdminKeyAdd.
func (c *AdminClient) KeyAdd(ctx context.Context, req AdminKeyAddRequest) (AdminKeyAddResponse, error) {
	var out AdminKeyAddResponse
	err := c.c().do(ctx, http.MethodPost, PathAdminKeyAdd, req, &out)
	return out, err
}

// KeyBind calls PathAdminKeyBind.
func (c *AdminClient) KeyBind(ctx context.Context, req AdminKeyBindRequest) (AdminKey, error) {
	var out AdminKey
	err := c.c().do(ctx, http.MethodPost, PathAdminKeyBind, req, &out)
	return out, err
}

// KeyUnbind calls PathAdminKeyUnbind.
func (c *AdminClient) KeyUnbind(ctx context.Context, req AdminKeyBindRequest) (AdminKey, error) {
	var out AdminKey
	err := c.c().do(ctx, http.MethodPost, PathAdminKeyUnbind, req, &out)
	return out, err
}

// KeyScope calls PathAdminKeyScope.
func (c *AdminClient) KeyScope(ctx context.Context, req AdminKeyScopeRequest) (AdminKey, error) {
	var out AdminKey
	err := c.c().do(ctx, http.MethodPost, PathAdminKeyScope, req, &out)
	return out, err
}

// KeyRevoke calls PathAdminKeyRevoke.
func (c *AdminClient) KeyRevoke(ctx context.Context, req AdminKeyRevokeRequest) (AdminKey, error) {
	var out AdminKey
	err := c.c().do(ctx, http.MethodPost, PathAdminKeyRevoke, req, &out)
	return out, err
}

// Audit calls PathAdminAudit; limit <= 0 uses the server default.
func (c *AdminClient) Audit(ctx context.Context, limit int) (AdminAuditResponse, error) {
	return c.AuditBefore(ctx, limit, 0)
}

// AuditBefore is Audit for the entries older than the id before (> 0).
func (c *AdminClient) AuditBefore(ctx context.Context, limit int, before int64) (AdminAuditResponse, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if before > 0 {
		q.Set("before", strconv.FormatInt(before, 10))
	}
	path := PathAdminAudit
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out AdminAuditResponse
	err := c.c().do(ctx, http.MethodGet, path, nil, &out)
	return out, err
}

// Whoami calls PathAdminWhoami.
func (c *AdminClient) Whoami(ctx context.Context) (AdminWhoamiResponse, error) {
	var out AdminWhoamiResponse
	err := c.c().do(ctx, http.MethodGet, PathAdminWhoami, nil, &out)
	return out, err
}

// Login calls PathAdminLogin (no token needed).
func (c *AdminClient) Login(ctx context.Context, req AdminLoginRequest) (AdminLoginResponse, error) {
	var out AdminLoginResponse
	err := c.c().do(ctx, http.MethodPost, PathAdminLogin, req, &out)
	return out, err
}

// Logout calls PathAdminLogout: the session token of c ends at once.
func (c *AdminClient) Logout(ctx context.Context) error {
	var out struct{}
	return c.c().do(ctx, http.MethodPost, PathAdminLogout, struct{}{}, &out)
}

// Passwd calls PathAdminPasswd (a session token is required).
func (c *AdminClient) Passwd(ctx context.Context, req AdminPasswdRequest) (AdminPasswdResponse, error) {
	var out AdminPasswdResponse
	err := c.c().do(ctx, http.MethodPost, PathAdminPasswd, req, &out)
	return out, err
}

// Backup streams the git bundle of a vault (PathAdminBackup) to w and returns
// the number of bytes written.
func (c *AdminClient) Backup(ctx context.Context, vault string, w io.Writer) (int64, error) {
	return c.download(ctx, PathAdminBackup, "?vault="+url.QueryEscape(vault), w)
}

// Archive streams the tar.gz of a vault (PathAdminArchive) to w.
func (c *AdminClient) Archive(ctx context.Context, vault string, w io.Writer) (int64, error) {
	return c.download(ctx, PathAdminArchive, "?vault="+url.QueryEscape(vault), w)
}

// CatalogBackup streams a consistent copy of the catalog
// (PathAdminCatalogBackup) to w.
func (c *AdminClient) CatalogBackup(ctx context.Context, w io.Writer) (int64, error) {
	return c.download(ctx, PathAdminCatalogBackup, "", w)
}

// Spaces calls PathAdminSpaces for vault.
func (c *AdminClient) Spaces(ctx context.Context, vault string) (AdminSpacesResponse, error) {
	var out AdminSpacesResponse
	err := c.c().do(ctx, http.MethodGet, PathAdminSpaces+"?vault="+url.QueryEscape(vault), nil, &out)
	return out, err
}

// SpaceAdd calls PathAdminSpaceAdd.
func (c *AdminClient) SpaceAdd(ctx context.Context, req AdminSpace) (AdminSpace, error) {
	var out AdminSpace
	err := c.c().do(ctx, http.MethodPost, PathAdminSpaceAdd, req, &out)
	return out, err
}

// SpaceUpdate calls PathAdminSpaceUpdate.
func (c *AdminClient) SpaceUpdate(ctx context.Context, req AdminSpaceUpdateRequest) (AdminSpace, error) {
	var out AdminSpace
	err := c.c().do(ctx, http.MethodPost, PathAdminSpaceUpdate, req, &out)
	return out, err
}

// SpaceRemove calls PathAdminSpaceRemove and returns the removed space.
func (c *AdminClient) SpaceRemove(ctx context.Context, req AdminSpaceRemoveRequest) (AdminSpace, error) {
	var out AdminSpace
	err := c.c().do(ctx, http.MethodPost, PathAdminSpaceRemove, req, &out)
	return out, err
}

// download is a GET whose body is a file. It has no overall timeout (a vault
// can be large); ctx bounds it. query starts with "?" or is empty.
func (c *AdminClient) download(ctx context.Context, path, query string, w io.Writer) (int64, error) {
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.BaseURL, "/")+path+query, nil)
	if err != nil {
		return 0, fmt.Errorf("build request: %w", err)
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("GET %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return 0, decodeError(resp.StatusCode, raw)
	}
	n, err := io.Copy(w, resp.Body)
	if err != nil {
		return n, fmt.Errorf("download %s: %w", path, err)
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		return n, fmt.Errorf("download %s: got %d bytes, expected %d", path, n, resp.ContentLength)
	}
	return n, nil
}

// Import uploads a tar.gz of a vault directory (body) into vault. Without
// force the vault must be empty. The upload has no overall timeout; ctx bounds it.
func (c *AdminClient) Import(ctx context.Context, vault string, force bool, body io.Reader) (AdminImportResponse, error) {
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{}
	}
	q := "?vault=" + url.QueryEscape(vault)
	if force {
		q += "&force=1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+PathAdminImport+q, body)
	if err != nil {
		return AdminImportResponse{}, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/gzip")
	req.Header.Set("Accept", "application/json")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return AdminImportResponse{}, fmt.Errorf("POST %s: %w", PathAdminImport, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return AdminImportResponse{}, decodeError(resp.StatusCode, raw)
	}
	var out AdminImportResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBody)).Decode(&out); err != nil {
		return out, fmt.Errorf("decode import response: %w", err)
	}
	return out, nil
}
