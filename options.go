package dopbase

import (
	"log/slog"
	"net/http"
	"time"
)

// RefreshMode decides how values stay fresh after the first Load.
type RefreshMode string

const (
	// RefreshAuto picks RefreshTTL on serverless platforms (AWS Lambda,
	// Cloud Run, Cloud Functions, Azure Functions, Vercel, Netlify) and
	// RefreshPoll everywhere else.
	RefreshAuto RefreshMode = ""
	// RefreshOnce fetches once, at the first Load.
	RefreshOnce RefreshMode = "once"
	// RefreshPoll checks every Interval in a background goroutine.
	RefreshPoll RefreshMode = "poll"
	// RefreshTTL trusts values for TTL. The next Load after that checks
	// with the server before it returns.
	RefreshTTL RefreshMode = "ttl"
)

// NoRetries turns retries off. Options.Retries of 0 means the default.
const NoRetries = -1

// Options configures a Client. The zero value reads everything from the
// environment and uses the defaults.
type Options struct {
	// Server is the Dopbase server, such as acme.dopbase.dev or
	// https://example.com/dopbase. Defaults to DOPBASE_SERVER.
	Server string
	// Token is a runner token, created in the Admin UI or with
	// `dopbase token create`. Defaults to DOPBASE_TOKEN. See
	// https://docs.dopbase.com/reference/glossary#runner-token.
	Token string
	// Env is the environment you expect the token to belong to (env_… or
	// project/env). The server refuses before reading any value if the token
	// belongs to another one. Defaults to DOPBASE_ENV. See
	// https://docs.dopbase.com/cli/environment-targeting.
	Env string

	// Refresh defaults to RefreshAuto.
	Refresh RefreshMode
	// Interval is how often RefreshPoll checks. Default 5m, minimum 15s.
	Interval time.Duration
	// TTL is how long RefreshTTL trusts values. Default 60s.
	TTL time.Duration
	// Timeout applies to each request. Default 5s.
	Timeout time.Duration
	// Retries after a network error, 5xx, 408 or 429. 0 means the default
	// of 2, NoRetries means none, and the most is 5.
	Retries int

	// Defaults holds values for keys the server doesn't return.
	Defaults map[string]string
	// Validate checks the values before the client uses them. Return an
	// Issues to report failures per key. Keep secret values out of the
	// messages: they end up in the returned error.
	Validate func(values map[string]string) error

	// Fallback keeps an encrypted copy of the last good values for cold
	// starts and outages. nil uses a FileStore in the default cache
	// directory, and NoFallback turns the copy off.
	Fallback Store
	// FallbackMaxAge is how old the stored copy may be and still be used
	// when the server is down. Default 7 days.
	FallbackMaxAge time.Duration

	// HTTPClient sends the requests. The SDK uses a copy that refuses
	// redirects, so the one passed in is never changed.
	HTTPClient *http.Client
	// Logger gets warnings and debug messages. Without one, warnings go to
	// slog.Default(), and DEBUG=dopbase turns on debug messages on stderr.
	Logger *slog.Logger
}
