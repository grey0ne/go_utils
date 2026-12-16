package apix

import (
	"errors"
	"net/http"
)

// Error is a refused call: the JSON API answers {"error": Code, "message": Message, "fields":
// Fields} with Status, an MCP tool returns Message (and the fields) as the tool's error. Code is
// a fixed identifier a client acts on; Message is for people (and agents).
type Error struct {
	Status  int
	Code    string
	Message string
	// Fields: what is wrong with each field of the input (by its json name), optional.
	Fields map[string]string
}

func (e *Error) Error() string { return e.Message }

// The codes of the constructors below; a project may use its own with NewError.
const (
	CodeInvalidRequest  = "invalid_request" // the request does not fit the operation's schema
	CodeInvalid         = "invalid"         // the values are refused (validation)
	CodeUnauthorized    = "unauthorized"
	CodeForbidden       = "forbidden"
	CodeNotFound        = "not_found"
	CodeConflict        = "conflict"
	CodeTooManyRequests = "too_many_requests"
	CodeUnavailable     = "unavailable"
	CodeInternal        = "internal"
)

// NewError is an error of any status and code.
func NewError(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

// BadRequest: the request does not fit the operation (400 invalid_request); Decode's errors.
func BadRequest(message string) *Error {
	return NewError(http.StatusBadRequest, CodeInvalidRequest, message)
}

// Invalid: the values are refused (422 invalid).
func Invalid(message string) *Error {
	return NewError(http.StatusUnprocessableEntity, CodeInvalid, message)
}

// InvalidField: one field's value is refused (422 invalid, fields[field] = message).
func InvalidField(field, message string) *Error {
	e := Invalid(field + ": " + message)
	e.Fields = map[string]string{field: message}
	return e
}

// Unauthorized: no or unknown credentials (401).
func Unauthorized(message string) *Error {
	return NewError(http.StatusUnauthorized, CodeUnauthorized, message)
}

// Forbidden: the caller may not do it (403).
func Forbidden(message string) *Error { return NewError(http.StatusForbidden, CodeForbidden, message) }

// NotFound: no such object, or not one the caller sees (404).
func NotFound(message string) *Error { return NewError(http.StatusNotFound, CodeNotFound, message) }

// Conflict: the state does not allow it (a duplicate, a stale version) (409).
func Conflict(message string) *Error { return NewError(http.StatusConflict, CodeConflict, message) }

// TooManyRequests: a rate limit (429).
func TooManyRequests(message string) *Error {
	return NewError(http.StatusTooManyRequests, CodeTooManyRequests, message)
}

// Unavailable: a service the operation needs is down; try again later (503).
func Unavailable(message string) *Error {
	return NewError(http.StatusServiceUnavailable, CodeUnavailable, message)
}

// AsError is err as an *Error, or nil.
func AsError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return nil
}

// errorBody is the JSON of an *Error.
type errorBody struct {
	Error   string            `json:"error" jsonschema:"a fixed code: invalid_request, invalid, unauthorized, forbidden, not_found, conflict, too_many_requests, unavailable, internal"`
	Message string            `json:"message" jsonschema:"what went wrong, for people"`
	Fields  map[string]string `json:"fields,omitempty" jsonschema:"what is wrong with each field of the input"`
}

// WriteError answers a refused API request: an *Error with its status, any other error as
// 500 internal (log it first: its text is not shown).
func WriteError(w http.ResponseWriter, err error) {
	e := AsError(err)
	if e == nil {
		e = NewError(http.StatusInternalServerError, CodeInternal, "internal error")
	}
	if e.Status == http.StatusUnauthorized && w.Header().Get("WWW-Authenticate") == "" {
		w.Header().Set("WWW-Authenticate", `Bearer`)
	}
	writeJSON(w, e.Status, errorBody{Error: e.Code, Message: e.Message, Fields: e.Fields})
}
