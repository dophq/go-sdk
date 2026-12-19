package dopbase

import (
	"net/url"
	"regexp"
	"strings"
	"time"
)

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
