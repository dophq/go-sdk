package dopbase

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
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
	// Token is a runner token. Defaults to DOPBASE_TOKEN.
	Token string
	// Env is the environment you expect the token to belong to (env_… or
	// project/env). The server refuses before reading any value if the token
	// belongs to another one. Defaults to DOPBASE_ENV.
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

// RedactedToken is how the token appears anywhere a person could read it.
const RedactedToken = "dbs_***"

func (o Options) String() string {
	return fmt.Sprintf("dopbase.Options{Server: %q, Token: %s, Env: %q, Refresh: %q}",
		o.Server, redactToken(o.Token), o.Env, o.Refresh)
}

// GoString keeps the token out of %#v.
func (o Options) GoString() string { return o.String() }

// Format keeps the token out of %v and %+v.
func (o Options) Format(f fmt.State, verb rune) { formatRedacted(f, verb, o.String()) }

// LogValue keeps the token out of slog output.
func (o Options) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("server", o.Server),
		slog.String("token", redactToken(o.Token)),
		slog.String("env", o.Env),
	)
}

func redactToken(token string) string {
	if token == "" {
		return `""`
	}
	return RedactedToken
}

func formatRedacted(f fmt.State, verb rune, text string) {
	if verb == 'q' {
		text = strconv.Quote(text)
	}
	_, _ = f.Write([]byte(text))
}

type config struct {
	// baseURL is the server's origin plus any base path, with no trailing
	// slash, normalized the way a WHATWG URL's origin is. It feeds the cache
	// id and the cache key, so it must match the Node SDK byte for byte.
	baseURL        string
	endpoint       string
	token          string
	reference      string
	refresh        RefreshMode
	interval       time.Duration
	ttl            time.Duration
	timeout        time.Duration
	retries        int
	fallbackMaxAge time.Duration
	longRunning    bool
}

const (
	runtimePath           = "/api/v1/runtime/secrets"
	minInterval           = 15 * time.Second
	defaultInterval       = 5 * time.Minute
	defaultTTL            = 60 * time.Second
	defaultTimeout        = 5 * time.Second
	defaultRetries        = 2
	maxRetries            = 5
	defaultFallbackMaxAge = 7 * 24 * time.Hour
)

var tokenPattern = regexp.MustCompile(`^dbs_[A-Za-z0-9_-]{43}$`)

func resolveConfig(o Options) (config, error) {
	baseURL, err := normalizeServer(firstNonEmpty(o.Server, readEnv("DOPBASE_SERVER")))
	if err != nil {
		return config{}, err
	}
	token, err := checkToken(firstNonEmpty(o.Token, readEnv("DOPBASE_TOKEN")))
	if err != nil {
		return config{}, err
	}
	reference := firstNonEmpty(o.Env, readEnv("DOPBASE_ENV"))
	endpoint := baseURL + runtimePath
	if reference != "" {
		endpoint += "?reference=" + encodeURIComponent(reference)
	}

	longRunning := !onServerless()
	refresh, err := resolveRefresh(o.Refresh, longRunning)
	if err != nil {
		return config{}, err
	}
	interval, err := durationOr(o.Interval, defaultInterval, "Interval")
	if err != nil {
		return config{}, err
	}
	if interval < minInterval {
		return config{}, configError(codeConfigInvalid, "Interval must be at least 15s.")
	}
	ttl, err := durationOr(o.TTL, defaultTTL, "TTL")
	if err != nil {
		return config{}, err
	}
	timeout, err := durationOr(o.Timeout, defaultTimeout, "Timeout")
	if err != nil {
		return config{}, err
	}
	retries := o.Retries
	switch {
	case retries == 0:
		retries = defaultRetries
	case retries == NoRetries:
		retries = 0
	case retries < 0 || retries > maxRetries:
		return config{}, configError(codeConfigInvalid, "Retries must be from 0 to 5, or NoRetries.")
	}
	fallbackMaxAge, err := durationOr(o.FallbackMaxAge, defaultFallbackMaxAge, "FallbackMaxAge")
	if err != nil {
		return config{}, err
	}

	return config{
		baseURL:        baseURL,
		endpoint:       endpoint,
		token:          token,
		reference:      reference,
		refresh:        refresh,
		interval:       interval,
		ttl:            ttl,
		timeout:        timeout,
		retries:        retries,
		fallbackMaxAge: fallbackMaxAge,
		longRunning:    longRunning,
	}, nil
}

func durationOr(value, fallback time.Duration, name string) (time.Duration, error) {
	if value < 0 {
		return 0, configError(codeConfigInvalid, name+" can't be negative.")
	}
	if value == 0 {
		return fallback, nil
	}
	return value, nil
}

var schemePattern = regexp.MustCompile(`(?i)^[a-z][a-z\d+.-]*://`)

// normalizeServer turns acme.dopbase.dev into https://acme.dopbase.dev. It
// keeps a base path and drops a trailing slash.
func normalizeServer(raw string) (string, error) {
	host := strings.TrimSpace(raw)
	if host == "" {
		return "", configError(codeHostMissing,
			"No Dopbase server. Set DOPBASE_SERVER (for example acme.dopbase.dev) or pass Options.Server."+oldNameHint())
	}
	if !schemePattern.MatchString(host) {
		host = "https://" + host
	}
	invalid := func() (string, error) {
		return "", configError(codeHostInvalid, "DOPBASE_SERVER isn't a valid host or URL.")
	}
	u, err := url.Parse(host)
	if err != nil {
		return invalid()
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "dop" {
		return "", configError(codeHostInvalid,
			"dop:// connection strings aren't supported. Set DOPBASE_SERVER and DOPBASE_TOKEN instead.")
	}
	if scheme != "https" && scheme != "http" {
		return "", configError(codeHostInvalid, "DOPBASE_SERVER must use https://.")
	}
	if u.User != nil {
		return "", configError(codeHostInvalid, "DOPBASE_SERVER can't contain credentials. Put the token in DOPBASE_TOKEN.")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", configError(codeHostInvalid, "DOPBASE_SERVER can't have a query string or #fragment.")
	}
	hostname := strings.ToLower(u.Hostname())
	if hostname == "" {
		return invalid()
	}
	for _, r := range hostname {
		// A WHATWG URL would turn this into punycode; Go's standard library
		// can't, and a different form would change the cache key.
		if r > 0x7f {
			return "", configError(codeHostInvalid, "DOPBASE_SERVER must be ASCII. Write an international domain in its xn-- form.")
		}
	}
	if scheme == "http" && !isLocalHost(hostname) {
		return "", configError(codeHostInsecure, "Plain http:// is only allowed for localhost. Use https:// for this host.")
	}

	origin := scheme + "://"
	if strings.Contains(hostname, ":") {
		origin += "[" + hostname + "]"
	} else {
		origin += hostname
	}
	if port := u.Port(); port != "" && !(scheme == "https" && port == "443") && !(scheme == "http" && port == "80") {
		origin += ":" + port
	}
	return origin + strings.TrimRight(u.EscapedPath(), "/"), nil
}

func isLocalHost(hostname string) bool {
	return hostname == "localhost" || hostname == "127.0.0.1" || hostname == "::1"
}

// oldNameHint covers two names that look right but aren't read: Dopbase 0.2.4
// renamed the CLI's DOPBASE_URL to DOPBASE_SERVER, and to a Dopbase server
// DOPBASE_HOST is the address it listens on.
func oldNameHint() string {
	var set []string
	for _, name := range []string{"DOPBASE_HOST", "DOPBASE_URL"} {
		if readEnv(name) != "" {
			set = append(set, name)
		}
	}
	switch len(set) {
	case 0:
		return ""
	case 1:
		return "\n" + set[0] + " is set, but the SDK reads the server only from DOPBASE_SERVER."
	default:
		return "\n" + strings.Join(set, " and ") + " are set, but the SDK reads the server only from DOPBASE_SERVER."
	}
}

func checkToken(raw string) (string, error) {
	token := strings.TrimSpace(raw)
	if token == "" {
		return "", configError(codeTokenMissing, "No runner token. Set DOPBASE_TOKEN or pass Options.Token.")
	}
	if !tokenPattern.MatchString(token) {
		return "", configError(codeTokenInvalid, "DOPBASE_TOKEN isn't a runner token. It should be dbs_ followed by 43 characters.")
	}
	return token, nil
}

func resolveRefresh(mode RefreshMode, longRunning bool) (RefreshMode, error) {
	switch mode {
	case RefreshAuto, "auto":
		if longRunning {
			return RefreshPoll, nil
		}
		return RefreshTTL, nil
	case RefreshOnce, RefreshPoll, RefreshTTL:
		return mode, nil
	case "stream":
		return "", configError(codeConfigInvalid,
			"Refresh \"stream\" needs change events from the Dopbase server, which aren't available yet. Use RefreshPoll.")
	default:
		return "", configError(codeConfigInvalid, `Refresh must be RefreshAuto, RefreshOnce, RefreshPoll or RefreshTTL.`)
	}
}

// serverlessEnv marks platforms that freeze or stop the process between
// requests, where a polling goroutine can't run.
var serverlessEnv = []string{
	"VERCEL",
	"AWS_LAMBDA_FUNCTION_NAME",
	"NETLIFY",
	"K_SERVICE",
	"FUNCTION_TARGET",
	"FUNCTIONS_WORKER_RUNTIME",
}

func onServerless() bool {
	for _, name := range serverlessEnv {
		if readEnv(name) != "" {
			return true
		}
	}
	return false
}

// encodeURIComponent escapes a query value with spaces as %20, as the Node
// SDK does, so a reference with a space reaches the server the same way.
func encodeURIComponent(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
