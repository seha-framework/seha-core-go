package kernel

import (
	"fmt"
	"time"

	"github.com/seha-framework/seha-core-go/schema"
)

type entry struct {
	Code    string
	Status  int
	Message string
}

// catalog is the same in every core. Messages are translated when the response is written.
var catalog = map[string]entry{
	"request.malformed":      {"SEHA-REQ-0001", 400, "Malformed request."},
	"request.param_repeated": {"SEHA-REQ-0002", 400, "Repeated query parameter."},
	"request.method_denied":  {"SEHA-REQ-0003", 405, "Method not allowed on this resource."},
	"request.too_large":      {"SEHA-REQ-0004", 413, "Request body too large."},
	"request.media_type":     {"SEHA-REQ-0005", 415, "Unsupported content type."},
	"auth.missing":           {"SEHA-AUTH-0001", 401, "Authentication required."},
	"auth.invalid":           {"SEHA-AUTH-0002", 401, "Invalid authentication."},
	"auth.expired":           {"SEHA-AUTH-0003", 401, "Authentication expired."},
	"auth.revoked":           {"SEHA-AUTH-0004", 401, "Authentication revoked."},
	"authz.scope_missing":    {"SEHA-AUTHZ-0001", 403, "Insufficient rights."},
	"csrf.invalid":           {"SEHA-CSRF-0001", 403, "Invalid CSRF token."},
	"cors.origin_denied":     {"SEHA-CORS-0001", 403, "Origin not allowed."},
	"resource.not_found":     {"SEHA-RES-0001", 404, "Resource not found."},
	"resource.conflict":      {"SEHA-RES-0002", 409, "Conflict with the state of the resource."},
	"idempotency.mismatch":   {"SEHA-IDEM-0001", 409, "Idempotency key already used for another request."},
	"input.invalid":          {"SEHA-VAL-0001", 422, "The request contains invalid fields."},
	"rate.exceeded":          {"SEHA-RATE-0001", 429, "Request rate limit exceeded."},
	"system.fault":           {"SEHA-SYS-0001", 500, "Internal error."},
	"system.unavailable":     {"SEHA-SYS-0002", 503, "Service temporarily unavailable."},
}

// Error is an error that can be shown to the client.
type Error struct {
	Kind    string
	Message string
	Fields  []schema.FieldError
	Err     error // internal cause, never shown outside local debug
	// RetryAfter, when not zero, sets the Retry-After header (429, 503).
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Kind, e.Err)
	}
	return e.Kind
}

func (e *Error) Unwrap() error { return e.Err }

// Fail builds an error from a catalogue kind.
// An empty message means the catalogue default.
func Fail(kind, message string) *Error {
	return &Error{Kind: kind, Message: message}
}

// Wrap attaches an internal cause.
func (e *Error) Wrap(err error) *Error {
	e.Err = err
	return e
}

func lookup(kind string) (entry, bool) {
	en, ok := catalog[kind]
	return en, ok
}
