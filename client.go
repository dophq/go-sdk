package dopbase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Source says where the values came from.
type Source string

const (
	// SourceLive: the server sent or confirmed these values.
	SourceLive Source = "live"
	// SourceStore: the values came from the encrypted copy and the server
	// hasn't confirmed them yet.
	SourceStore Source = "store"
)

// Snapshot describes the values a Client holds.
type Snapshot struct {
	Project       string
	ProjectID     string
	Environment   string
	EnvironmentID string
	Revision      string
	// FetchedAt is when the server last confirmed these values.
	FetchedAt time.Time
	Source    Source
	// Stale: the last refresh failed, or refreshing stopped after the
	// token was refused.
	Stale bool
}

// Client loads the secrets of one Dopbase environment with a runner token and
// keeps them fresh. Create one at startup and share it: it's safe for
// concurrent use. Load does the network work and is cheap to call again.
type Client struct {
	cfg      config
	api      *runtimeAPI
	validate func(map[string]string) error
	defaults map[string]string
	store    Store
	keys     cacheKeys
	logger   *slog.Logger
	debugOn  bool

	// ctx lives as long as the client. Shared requests run on it, so one
	// caller cancelling its own context doesn't fail the others.
	ctx    context.Context
	cancel context.CancelFunc

	mu    sync.RWMutex
	state *storedState
	// source of state: SourceStore until the server confirms the copy.
	source Source
	// etag is sent as If-None-Match. It moves ahead of state when new values
	// fail Validate, so the same rejected revision isn't downloaded again.
	etag     string
	values   map[string]string
	loading  *flight
	inflight *flight
	timer    *time.Timer
	failures int
	// failedAt is when the last check failed. In RefreshTTL, Load doesn't
	// wait on another check for one TTL after it.
	failedAt time.Time
	// persistedAt is fetchedAt of the copy last written to the store.
	persistedAt time.Time
	stale       bool
	// rejected is set while the server's current revision is one Validate refused.
	rejected *Error
	// stopped is the access error that ended refreshing.
	stopped  *Error
	closed   bool
	sync     *InjectOptions
	injected map[string]bool
	env      envVars

	nextID   int
	onChange []changeSubscription
	onErrors []errorSubscription
}

var debugPattern = regexp.MustCompile(`(^|,)\s*(dopbase|dopbase:\*|\*)\s*(,|$)`)

// New checks the options and returns a Client. It makes no network call.
func New(opts Options) (*Client, error) {
	cfg, err := resolveConfig(opts)
	if err != nil {
		return nil, err
	}
	c := &Client{
		cfg:      cfg,
		validate: opts.Validate,
		source:   SourceLive,
		injected: map[string]bool{},
		env:      osEnv{},
		values:   map[string]string{},
	}
	if opts.Defaults != nil {
		c.defaults = make(map[string]string, len(opts.Defaults))
		for k, v := range opts.Defaults {
			c.defaults[k] = v
		}
	}
	switch {
	case opts.Fallback == NoFallback:
	case opts.Fallback != nil:
		c.store = opts.Fallback
	default:
		c.store = NewFileStore(defaultCacheDir(cfg.longRunning))
	}
	if c.store != nil {
		if c.keys, err = deriveCacheKeys(cfg.baseURL, cfg.token); err != nil {
			return nil, &Error{kind: ErrConfig, Code: codeConfigInvalid, msg: "Couldn't derive the key for the stored copy.", err: err}
		}
	}

	c.debugOn = opts.Logger != nil || debugPattern.MatchString(readEnv("DEBUG"))
	switch {
	case opts.Logger != nil:
		c.logger = opts.Logger
	case c.debugOn:
		c.logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	default:
		c.logger = slog.Default()
	}

	c.api = &runtimeAPI{
		endpoint:  cfg.endpoint,
		baseURL:   cfg.baseURL,
		token:     cfg.token,
		timeout:   cfg.timeout,
		retries:   cfg.retries,
		userAgent: "dopbase-go/" + Version + " go/" + strings.TrimPrefix(runtime.Version(), "go"),
		client:    newHTTPClient(opts.HTTPClient),
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	return c, nil
}

// Load fetches the secrets the first time, then keeps them fresh as Refresh
// says. Later calls return at once, unless RefreshTTL finds the values older
// than TTL: then Load checks with the server first. A failed check keeps the
// values and goes to OnError instead of being returned.
//
// If ctx ends first, Load returns an error with Code "ABORTED" that matches
// ctx.Err() with errors.Is. The request carries on for other callers.
func (c *Client) Load(ctx context.Context) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return c.closedError()
	}
	if c.state == nil {
		f := c.loading
		if f == nil {
			f = c.start(&c.loading, c.firstLoad)
		}
		c.mu.Unlock()
		return c.wait(ctx, f)
	}
	if c.cfg.refresh != RefreshTTL || !c.dueLocked(time.Now()) {
		c.mu.Unlock()
		return nil
	}
	f := c.revalidateLocked()
	c.mu.Unlock()
	err := c.wait(ctx, f)
	if err != nil && ctx.Err() == nil {
		// The values are still good to serve; the failure is reported, not returned.
		c.emitError(err)
		return nil
	}
	return err
}

// Refresh checks with the server now, whatever the refresh mode. It fails if
// the check fails, if the token was refused earlier, or while the server's
// current values fail Validate.
func (c *Client) Refresh(ctx context.Context) (Snapshot, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return Snapshot{}, c.closedError()
	}
	if c.state == nil {
		c.mu.Unlock()
		if err := c.Load(ctx); err != nil {
			return Snapshot{}, err
		}
	} else {
		if c.stopped != nil {
			err := c.stopped
			c.mu.Unlock()
			return Snapshot{}, err
		}
		f := c.revalidateLocked()
		c.mu.Unlock()
		if err := c.wait(ctx, f); err != nil {
			return Snapshot{}, err
		}
		c.mu.RLock()
		rejected := c.rejected
		c.mu.RUnlock()
		// A 304 to a refused revision: the server answered, but these aren't its values.
		if rejected != nil {
			return Snapshot{}, rejected
		}
	}
	snapshot, _ := c.Snapshot()
	return snapshot, nil
}

// Get returns the value of key, or "" if it isn't set or nothing is loaded.
func (c *Client) Get(key string) string {
	value, _ := c.Lookup(key)
	return value
}

// Lookup returns the value of key and whether it is set.
func (c *Client) Lookup(key string) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	value, ok := c.values[key]
	return value, ok
}

// Has reports whether key is set.
func (c *Client) Has(key string) bool {
	_, ok := c.Lookup(key)
	return ok
}

// Require returns the value of key, or an error matching ErrNotLoaded before
// the first Load, or ErrKeyMissing when the key isn't set.
func (c *Client) Require(key string) (string, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.state == nil {
		return "", notLoadedError()
	}
	value, ok := c.values[key]
	if !ok {
		return "", newError(ErrKeyMissing, codeKeyMissing,
			fmt.Sprintf("%s isn't set in %q.", key, c.state.snapshot.Environment))
	}
	return value, nil
}

// All returns a copy of every value. It's empty before the first Load.
func (c *Client) All() map[string]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	all := make(map[string]string, len(c.values))
	for k, v := range c.values {
		all[k] = v
	}
	return all
}

// Snapshot says where the values came from and how fresh they are. ok is
// false before the first Load.
func (c *Client) Snapshot() (snapshot Snapshot, ok bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.state == nil {
		return Snapshot{}, false
	}
	s := c.state.snapshot
	return Snapshot{
		Project:       s.Project,
		ProjectID:     s.ProjectID,
		Environment:   s.Environment,
		EnvironmentID: s.EnvironmentID,
		Revision:      s.Revision,
		FetchedAt:     c.state.fetchedAt,
		Source:        c.source,
		Stale:         c.stale || c.stopped != nil,
	}, true
}

// Close stops refreshing, cancels a request in progress and drops listeners.
// Values stay readable. It's safe to call more than once and from a listener.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	if c.timer != nil {
		c.timer.Stop()
	}
	c.onChange = nil
	c.onErrors = nil
	c.mu.Unlock()
	c.cancel()
	return nil
}

// LoadEnv loads the secrets once and injects them into the process
// environment, like a .env loader. Call it at the top of main:
//
//	if err := dopbase.LoadEnv(ctx); err != nil {
//		log.Fatal(err)
//	}
//
// Pass Options to configure the client; Refresh defaults to RefreshOnce.
func LoadEnv(ctx context.Context, opts ...Options) error {
	if len(opts) > 1 {
		return configError(codeConfigInvalid, "LoadEnv takes at most one Options.")
	}
	var o Options
	if len(opts) == 1 {
		o = opts[0]
	}
	if o.Refresh == RefreshAuto {
		o.Refresh = RefreshOnce
	}
	c, err := New(o)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.Load(ctx); err != nil {
		return err
	}
	return c.Inject(InjectOptions{})
}

func (c *Client) debug(message string) {
	if c.debugOn {
		c.logger.Debug("[dopbase] " + message)
	}
}

func (c *Client) warn(message string) {
	c.logger.Warn("[dopbase] " + message)
}

func (c *Client) closedError() *Error {
	return newError(ErrClosed, codeClosed, "This dopbase.Client was closed.")
}

func notLoadedError() *Error {
	return newError(ErrNotLoaded, codeNotLoaded, "Secrets are not loaded yet. Call Load first.")
}

// validateError lists one issue per line, so a long list stays readable.
func validateError(environment string, err error) *Error {
	var issues Issues
	if !errors.As(err, &issues) {
		issues = Issues{{Message: err.Error()}}
	}
	lines := []string{fmt.Sprintf("The secrets in %q didn't pass Validate:", environment)}
	for _, issue := range issues {
		lines = append(lines, "  - "+issue.line())
	}
	lines = append(lines, "Fix them in Dopbase, or change Validate.")
	return &Error{
		kind:   ErrValidation,
		Code:   codeSchema,
		Issues: append([]Issue(nil), issues...),
		msg:    strings.Join(lines, "\n"),
		err:    err,
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
