// Package apperr defines the structured error shared by the send gate, the store and the
// HTTP layer. The API turns Status, Code and Detail straight into the contract's error
// envelope: {"error": {"code", "message", "detail"}}.
package apperr

import (
	"errors"
	"fmt"
	"net/http"
)

// Error is an error with a stable machine-readable code and the HTTP status it maps to.
type Error struct {
	Code    string
	Status  int
	Message string
	Detail  any
}

// Error implements the error interface.
func (e *Error) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// New builds an Error.
func New(code string, status int, message string) *Error {
	return &Error{Code: code, Status: status, Message: message}
}

// WithDetail returns a copy of the error carrying detail.
func (e *Error) WithDetail(detail any) *Error {
	c := *e
	c.Detail = detail
	return &c
}

// As extracts an *Error from err, if there is one in its chain.
func As(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// BadRequest is a 400 with the given code.
func BadRequest(code, message string) *Error { return New(code, http.StatusBadRequest, message) }

// NotFound is a 404 with the given code.
func NotFound(code, message string) *Error { return New(code, http.StatusNotFound, message) }

// Conflict is a 409 with the given code.
func Conflict(code, message string) *Error { return New(code, http.StatusConflict, message) }

// Forbidden is a 403 with the given code.
func Forbidden(code, message string) *Error { return New(code, http.StatusForbidden, message) }

// TooManyRequests is a 429 with the given code.
func TooManyRequests(code, message string) *Error {
	return New(code, http.StatusTooManyRequests, message)
}

// Unavailable is a 503 with the given code.
func Unavailable(code, message string) *Error {
	return New(code, http.StatusServiceUnavailable, message)
}
