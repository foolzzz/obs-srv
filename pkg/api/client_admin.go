package api

import (
	"context"
	"net/http"
	"strconv"
)

func (c *AdminClient) c() *Client { return &Client{BaseURL: c.BaseURL, Token: c.Token, HTTP: c.HTTP} }

// Spaces calls PathAdminSpaces.
func (c *AdminClient) Spaces(ctx context.Context) (AdminSpacesResponse, error) {
	var out AdminSpacesResponse
	err := c.c().do(ctx, http.MethodGet, PathAdminSpaces, nil, &out)
	return out, err
}

// SpaceAdd calls PathAdminSpaceAdd.
func (c *AdminClient) SpaceAdd(ctx context.Context, req AdminSpaceRequest) (AdminSpace, error) {
	var out AdminSpace
	err := c.c().do(ctx, http.MethodPost, PathAdminSpaceAdd, req, &out)
	return out, err
}

// SpaceUpdate calls PathAdminSpaceUpdate.
func (c *AdminClient) SpaceUpdate(ctx context.Context, req AdminSpaceRequest) (AdminSpace, error) {
	var out AdminSpace
	err := c.c().do(ctx, http.MethodPost, PathAdminSpaceUpdate, req, &out)
	return out, err
}

// SpaceRemove calls PathAdminSpaceRemove.
func (c *AdminClient) SpaceRemove(ctx context.Context, req AdminSpaceRemoveRequest) (AdminSpaceRemoveResponse, error) {
	var out AdminSpaceRemoveResponse
	err := c.c().do(ctx, http.MethodPost, PathAdminSpaceRemove, req, &out)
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

// KeyRevoke calls PathAdminKeyRevoke.
func (c *AdminClient) KeyRevoke(ctx context.Context, req AdminKeyRevokeRequest) (AdminKey, error) {
	var out AdminKey
	err := c.c().do(ctx, http.MethodPost, PathAdminKeyRevoke, req, &out)
	return out, err
}

// Audit calls PathAdminAudit; limit <= 0 uses the server default.
func (c *AdminClient) Audit(ctx context.Context, limit int) (AdminAuditResponse, error) {
	path := PathAdminAudit
	if limit > 0 {
		path += "?limit=" + strconv.Itoa(limit)
	}
	var out AdminAuditResponse
	err := c.c().do(ctx, http.MethodGet, path, nil, &out)
	return out, err
}
