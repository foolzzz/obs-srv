package api

import (
	"errors"
	"fmt"
	"net/http"
)

// ErrorCode is a stable, machine-readable error identifier.
type ErrorCode string

const (
	CodeBadRequest    ErrorCode = "bad_request"
	CodeSpaceRequired ErrorCode = "space_required" // the call must name a space; Details lists the candidates as []SpaceGrant
	CodeUnauthorized  ErrorCode = "unauthorized"
	CodeForbidden     ErrorCode = "forbidden"
	CodeNotFound      ErrorCode = "not_found"
	CodeConflict      ErrorCode = "conflict" // sha256 mismatch, file exists, case clash
	CodeTooLarge      ErrorCode = "too_large"
	CodeRateLimited   ErrorCode = "rate_limited"
	CodeReadOnly      ErrorCode = "read_only"
	CodeNotReady      ErrorCode = "not_ready"
	CodeInternal      ErrorCode = "internal"

	// CodePasswordChangeRequired: the admin account must change its password
	// before anything else (HTTP 403).
	CodePasswordChangeRequired ErrorCode = "password_change_required"
)

// HTTPStatus maps a code to its HTTP status.
func (c ErrorCode) HTTPStatus() int {
	switch c {
	case CodeBadRequest, CodeSpaceRequired:
		return http.StatusBadRequest
	case CodeUnauthorized:
		return http.StatusUnauthorized
	case CodeForbidden, CodeReadOnly, CodePasswordChangeRequired:
		return http.StatusForbidden
	case CodeNotFound:
		return http.StatusNotFound
	case CodeConflict:
		return http.StatusConflict
	case CodeTooLarge:
		return http.StatusRequestEntityTooLarge
	case CodeRateLimited:
		return http.StatusTooManyRequests
	case CodeNotReady:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

// Error is the error type returned by the service layer and carried on the
// wire as {"error": {...}}.
type Error struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
	Details any       `json:"details,omitempty"`
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %s", e.Code, e.Message) }

// ErrorBody is the JSON envelope for error responses.
type ErrorBody struct {
	Error *Error `json:"error"`
}

// Errorf builds an *Error.
func Errorf(code ErrorCode, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// AsError converts any error to *Error; unknown errors become CodeInternal.
func AsError(err error) *Error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return &Error{Code: CodeInternal, Message: err.Error()}
}

// IsCode reports whether err is an *Error with the given code.
func IsCode(err error, code ErrorCode) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}
