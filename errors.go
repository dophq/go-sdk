package dopbase

import (
	"errors"
	"strings"
	"time"
)

// Kinds of failure. Every error the SDK returns is an *Error that matches
// exactly one of these with errors.Is.
var (
	// ErrConfig: a missing or invalid server, token or option.
	ErrConfig = errors.New("dopbase: invalid configuration")
	// ErrAuth: the token is missing, revoked, expired, or isn't a runner
	// token. The SDK never falls back to the stored copy for it.
	ErrAuth = errors.New("dopbase: token refused")
	// ErrScope: the token belongs to another environment than Env names.
	ErrScope = errors.New("dopbase: token belongs to another environment")
	// ErrNetwork: the server couldn't be reached, didn't answer in time, or
	// the request was cancelled (Code "ABORTED").
	ErrNetwork = errors.New("dopbase: server unreachable")
	// ErrServer: the server answered with a 5xx, 408 or 429.
	ErrServer = errors.New("dopbase: server error")
	// ErrValidation: the response, or the values checked by Validate,
	// didn't pass. Issues lists what failed.
	ErrValidation = errors.New("dopbase: validation failed")
	// ErrUnsupportedServer: the server has no /api/v1/runtime/secrets.
	ErrUnsupportedServer = errors.New("dopbase: server too old")
	// ErrNotLoaded: values were asked for before the first Load.
	ErrNotLoaded = errors.New("dopbase: secrets not loaded")
	// ErrClosed: the client was closed.
	ErrClosed = errors.New("dopbase: client closed")
	// ErrKeyMissing: Require was asked for a key that isn't set.
	ErrKeyMissing = errors.New("dopbase: key not set")
)

// Error is the error type of every failure the SDK returns. Its message never
// contains a secret value or the token.
type Error struct {
	// Code is stable: the server's error code, or one of the SDK's own such
	// as TOKEN_MISSING, TIMEOUT or SCHEMA_INVALID.
	Code string
	// Status is the HTTP status when the error came from a response, else 0.
	Status int
	// RequestID is the server's X-Request-Id, to quote when reporting a problem.
	RequestID string
	// Issues lists what failed validation, by key where there is one.
	Issues Issues

	kind error
	msg  string
	err  error
	// retryAfter is the server's Retry-After, when it sent one.
	retryAfter    time.Duration
	hasRetryAfter bool
}

func (e *Error) Error() string { return e.msg }

// Unwrap returns the underlying cause, such as context.Canceled or the
// network error the HTTP client reported.
func (e *Error) Unwrap() error { return e.err }

// Is reports whether target is this error's kind, such as ErrAuth.
func (e *Error) Is(target error) bool { return e.kind != nil && target == e.kind }

// Issue is one validation failure. Key is empty when the issue isn't about
// a single key.
type Issue struct {
	Key     string
	Message string
}

// Issues is an error a Validate function can return to report failures per
// key. Each one appears on its own line of the SDK's error and in its Issues.
type Issues []Issue

// Error joins the issues with "; ", each written as "KEY: message" when it
// names a key.
func (is Issues) Error() string {
	parts := make([]string, len(is))
	for i, issue := range is {
		parts[i] = issue.line()
	}
	return strings.Join(parts, "; ")
}

func (i Issue) line() string {
	if i.Key == "" {
		return i.Message
	}
	return i.Key + ": " + i.Message
}

func newError(kind error, code, msg string) *Error {
	return &Error{kind: kind, Code: code, msg: msg}
}

func configError(code, msg string) *Error {
	return newError(ErrConfig, code, msg)
}

// isAvailabilityError reports errors worth retrying and worth falling back to
// the stored copy for. A cancelled request is neither: the caller or Close
// asked for it.
func isAvailabilityError(err error) bool {
	var e *Error
	if !errors.As(err, &e) || e.Code == codeAborted {
		return false
	}
	return e.kind == ErrNetwork || e.kind == ErrServer
}

// isAccessError reports errors that mean the token must stop pulling secrets.
func isAccessError(err error) bool {
	return errors.Is(err, ErrAuth) || errors.Is(err, ErrScope)
}

const (
	codeAborted        = "ABORTED"
	codeTimeout        = "TIMEOUT"
	codeTLS            = "TLS_ERROR"
	codeRefused        = "CONNECTION_REFUSED"
	codeDNS            = "DNS_ERROR"
	codeReset          = "CONNECTION_RESET"
	codeNetwork        = "NETWORK_ERROR"
	codeResponse       = "RESPONSE_INVALID"
	codeSchema         = "SCHEMA_INVALID"
	codeRedirect       = "REDIRECT_REFUSED"
	codeNotLoaded      = "NOT_LOADED"
	codeClosed         = "CLOSED"
	codeKeyMissing     = "KEY_MISSING"
	codeConfigInvalid  = "CONFIG_INVALID"
	codeHostMissing    = "HOST_MISSING"
	codeHostInvalid    = "HOST_INVALID"
	codeHostInsecure   = "HOST_INSECURE"
	codeTokenMissing   = "TOKEN_MISSING"
	codeTokenInvalid   = "TOKEN_INVALID"
	codeScopeInvalid   = "TOKEN_SCOPE_INVALID"
	codeRunnerRequired = "RUNNER_TOKEN_REQUIRED"
)
