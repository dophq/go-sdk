package dopbase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Version is the SDK's version, sent in the User-Agent header.
const Version = "0.1.0"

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

const (
	maxPollBackoff = 30 * time.Minute
	// A 304 only moves fetchedAt, which poll mode reads only for
	// FallbackMaxAge, so writing the copy hourly is enough.
	pollPersistUnchanged = time.Hour
)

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

type changeSubscription struct {
	id   int
	keys map[string]bool
	fn   func(values map[string]string, changes ChangeSet)
}

type errorSubscription struct {
	id int
	fn func(error)
}

// flight is one request shared by every caller that asks while it runs.
type flight struct {
	done chan struct{}
	err  error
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

// OnChange calls fn when values change. With keys, only when one of them
// changes. fn gets its own copy of every value and the keys that changed. It
// runs on the goroutine that refreshed, before Refresh returns. Call the
// returned function to stop.
func (c *Client) OnChange(fn func(values map[string]string, changes ChangeSet), keys ...string) (stop func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	id := c.nextID
	sub := changeSubscription{id: id, fn: fn}
	if len(keys) > 0 {
		sub.keys = toSet(keys)
	}
	c.onChange = append(c.onChange, sub)
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		for i, s := range c.onChange {
			if s.id == id {
				c.onChange = append(c.onChange[:i:i], c.onChange[i+1:]...)
				return
			}
		}
	}
}

// OnError calls fn with background refresh failures, which never crash the
// process. Without a listener they're logged as warnings. Call the returned
// function to stop.
func (c *Client) OnError(fn func(error)) (stop func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	id := c.nextID
	c.onErrors = append(c.onErrors, errorSubscription{id: id, fn: fn})
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		for i, s := range c.onErrors {
			if s.id == id {
				c.onErrors = append(c.onErrors[:i:i], c.onErrors[i+1:]...)
				return
			}
		}
	}
}

// Inject copies the values into the process environment, for code that reads
// os.Getenv. It leaves variables that are already set alone unless Override
// is on, and never sets PATH, HOME, PS1, PS2 or names starting with DOPBASE_,
// XDG_ or LC_. Names that make a program load extra code are skipped with a
// warning unless listed in Allow. Afterwards DOPBASE_TOKEN is removed from the
// environment, so child processes can't read it, unless KeepToken is on.
//
// The environment is shared by the whole process: call Inject at startup,
// before other goroutines read it.
func (c *Client) Inject(opts InjectOptions) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state == nil {
		return notLoadedError()
	}
	if err := c.injectLocked(opts); err != nil {
		return &Error{kind: ErrConfig, Code: "INJECT_FAILED", msg: "Couldn't write the secrets into the environment.", err: err}
	}
	if opts.Sync {
		synced := opts
		c.sync = &synced
	}
	return nil
}

func (c *Client) injectLocked(opts InjectOptions) error {
	result, err := inject(c.env, c.values, opts, c.injected)
	if err != nil {
		return err
	}
	if len(result.blocked) > 0 {
		c.warn("Not injecting " + strings.Join(result.blocked, ", ") +
			": these names load extra code. List them in InjectOptions.Allow to inject them anyway.")
	}
	if !opts.KeepToken {
		if err := takeEnv(c.env, "DOPBASE_TOKEN"); err != nil {
			return err
		}
	}
	c.debug(fmt.Sprintf("injected %d variables into the environment", len(result.set)))
	return nil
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

func (c *Client) String() string { return "dopbase.Client(" + c.cfg.baseURL + ")" }

// GoString keeps the token and values out of %#v.
func (c *Client) GoString() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	environment := "nil"
	if c.state != nil {
		environment = fmt.Sprintf("%q", c.state.snapshot.Environment)
	}
	return fmt.Sprintf("dopbase.Client{server: %q, token: %q, environment: %s, keys: %d}",
		c.cfg.baseURL, RedactedToken, environment, len(c.values))
}

// Format keeps the token and values out of %v and %+v.
func (c *Client) Format(f fmt.State, verb rune) {
	if verb == 's' || verb == 'q' {
		formatRedacted(f, verb, c.String())
		return
	}
	formatRedacted(f, verb, c.GoString())
}

// MarshalJSON keeps the token and values out of JSON.
func (c *Client) MarshalJSON() ([]byte, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var environment *string
	if c.state != nil {
		environment = &c.state.snapshot.Environment
	}
	return json.Marshal(struct {
		Server      string  `json:"server"`
		Environment *string `json:"environment"`
		Loaded      bool    `json:"loaded"`
	}{c.cfg.baseURL, environment, c.state != nil})
}

// LogValue keeps the token and values out of slog output.
func (c *Client) LogValue() slog.Value {
	c.mu.RLock()
	defer c.mu.RUnlock()
	attrs := []slog.Attr{slog.String("server", c.cfg.baseURL), slog.Bool("loaded", c.state != nil)}
	if c.state != nil {
		attrs = append(attrs, slog.String("environment", c.state.snapshot.Environment))
	}
	return slog.GroupValue(attrs...)
}

// start runs fn on the client's context and stores the flight in slot until
// it ends. fn returns listener calls to make once the slot is free, so a
// listener that calls Refresh starts a new request instead of waiting on its
// own. Called with c.mu held.
func (c *Client) start(slot **flight, fn func(ctx context.Context) (notify func(), err error)) *flight {
	f := &flight{done: make(chan struct{})}
	*slot = f
	go func() {
		notify, err := fn(c.ctx)
		c.mu.Lock()
		*slot = nil
		c.mu.Unlock()
		if notify != nil {
			notify()
		}
		f.err = err
		close(f.done)
	}()
	return f
}

func (c *Client) wait(ctx context.Context, f *flight) error {
	select {
	case <-f.done:
		return f.err
	case <-ctx.Done():
		return c.api.aborted(ctx.Err())
	}
}

func (c *Client) revalidateLocked() *flight {
	if c.inflight != nil {
		return c.inflight
	}
	return c.start(&c.inflight, c.fetchAndApply)
}

func (c *Client) dueLocked(now time.Time) bool {
	if c.stopped != nil || c.state == nil {
		return false
	}
	if now.Sub(c.state.fetchedAt) < c.cfg.ttl {
		return false
	}
	// During an outage, don't make every request wait out the timeout and retries again.
	return c.failedAt.IsZero() || now.Sub(c.failedAt) >= c.cfg.ttl
}

func (c *Client) firstLoad(ctx context.Context) (func(), error) {
	stored, haveStored := c.readStore(ctx)
	var age time.Duration
	if haveStored {
		age = time.Since(stored.fetchedAt)
	}
	if haveStored && c.cfg.refresh == RefreshTTL && age < c.cfg.ttl {
		_, err := c.apply(stored, SourceStore, true)
		if err == nil {
			c.debug(fmt.Sprintf("using the stored copy (%ds old)", int(age.Round(time.Second).Seconds())))
			return nil, nil
		}
		// Written before Validate changed, most likely. Ask the server, without its ETag.
		c.debug("ignoring the stored copy: " + err.Error())
		haveStored = false
	}

	etag := ""
	if haveStored {
		etag = stored.etag
	}
	result, err := c.api.fetch(ctx, etag)
	if err == nil {
		switch {
		case result.unchanged && haveStored:
			c.debug("the stored copy is current (304)")
			stored.etag, stored.fetchedAt = result.etag, time.Now()
			_, err = c.apply(stored, SourceLive, true)
		case !result.unchanged:
			_, err = c.apply(storedState{snapshot: result.snapshot, etag: result.etag, fetchedAt: time.Now()}, SourceLive, true)
		default:
			err = &Error{Code: codeResponse, RequestID: result.requestID, msg: "Dopbase answered 304 to a request without an ETag."}
		}
		if err != nil {
			return nil, err
		}
		c.persist(ctx)
		c.schedule()
		return nil, nil
	}

	if !isAvailabilityError(err) || !haveStored || age > c.cfg.fallbackMaxAge {
		return nil, err
	}
	if _, invalid := c.apply(stored, SourceStore, true); invalid != nil {
		// The outage is the error worth reporting, not the old copy failing Validate.
		c.debug("ignoring the stored copy: " + invalid.Error())
		return nil, err
	}
	c.warn(err.Error() + "\nUsing the stored copy from " + stored.fetchedAt.UTC().Format(time.RFC3339) + ".")
	c.mu.Lock()
	c.stale = true
	// So RefreshTTL serves this copy for one TTL instead of waiting out the outage again.
	c.failedAt = time.Now()
	c.mu.Unlock()
	c.schedule()
	return nil, nil
}

func (c *Client) fetchAndApply(ctx context.Context) (func(), error) {
	c.mu.RLock()
	etag := c.etag
	c.mu.RUnlock()
	result, err := c.api.fetch(ctx, etag)
	if ctx.Err() != nil {
		// Closed: nothing to report.
		return nil, nil
	}
	if err != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.failedAt = time.Now()
		if isAccessError(err) {
			// A revoked token must not keep pulling. Keep the values, stop asking.
			errors.As(err, &c.stopped)
			if c.timer != nil {
				c.timer.Stop()
			}
		} else {
			c.failures++
		}
		c.stale = true
		return nil, err
	}

	now := time.Now()
	c.mu.Lock()
	// The server answered, so polling needs no backoff even if Validate refuses the values.
	c.failures = 0
	persist := c.store != nil
	var notify func()
	if result.unchanged {
		if c.rejected != nil {
			// Still the revision Validate refused. The values held are older than the server's.
			c.failedAt, c.stale = now, true
			c.mu.Unlock()
			c.debug("no changes (304) to the refused revision")
			return nil, nil
		}
		c.state.fetchedAt = now
		c.source = SourceLive
		persist = persist && (c.cfg.refresh != RefreshPoll || now.Sub(c.persistedAt) >= pollPersistUnchanged)
		c.mu.Unlock()
		c.debug("no changes (304)")
	} else {
		c.mu.Unlock()
		notify, err = c.apply(storedState{snapshot: result.snapshot, etag: result.etag, fetchedAt: now}, SourceLive, false)
		if err != nil {
			c.mu.Lock()
			c.failedAt, c.stale = now, true
			c.mu.Unlock()
			return nil, err
		}
	}
	c.mu.Lock()
	c.failedAt, c.stale = time.Time{}, false
	c.mu.Unlock()
	if persist {
		c.persist(ctx)
	}
	return notify, nil
}

// apply makes state current, or returns the Validate error and keeps the old
// values. It returns the change notifications to send, if any.
func (c *Client) apply(state storedState, source Source, first bool) (func(), error) {
	values := toValues(state.snapshot.Entries, c.defaults)
	if c.validate != nil {
		check := make(map[string]string, len(values))
		for k, v := range values {
			check[k] = v
		}
		if err := c.validate(check); err != nil {
			rejected := validateError(state.snapshot.Environment, err)
			if !first {
				// Don't download the same rejected revision again on every check.
				c.mu.Lock()
				c.etag, c.rejected = state.etag, rejected
				c.mu.Unlock()
			}
			return nil, rejected
		}
	}

	c.mu.Lock()
	before := c.values
	c.state = &state
	c.source = source
	c.etag = state.etag
	c.rejected = nil
	c.values = values
	if first {
		c.mu.Unlock()
		return nil, nil
	}
	changes := diffValues(before, values)
	if changes.empty() {
		c.mu.Unlock()
		return nil, nil
	}
	if c.sync != nil {
		if err := c.injectLocked(*c.sync); err != nil {
			c.warn("Couldn't write the changed secrets into the environment: " + err.Error())
		}
	}
	subs := append([]changeSubscription(nil), c.onChange...)
	c.mu.Unlock()

	c.debug(fmt.Sprintf("revision %s: %d added, %d changed, %d removed",
		truncate(state.snapshot.Revision, 12), len(changes.Added), len(changes.Changed), len(changes.Removed)))
	return func() {
		for _, sub := range subs {
			if sub.keys != nil && !changes.touches(sub.keys) {
				continue
			}
			c.call(func() { sub.fn(c.All(), changes) }, "An OnChange listener")
		}
	}, nil
}

func (c *Client) schedule() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.scheduleLocked()
}

func (c *Client) scheduleLocked() {
	if c.cfg.refresh != RefreshPoll || c.closed || c.stopped != nil || c.state == nil {
		return
	}
	interval := c.cfg.interval
	ceiling := max(interval, maxPollBackoff)
	base := interval
	for i := 0; i < c.failures && base < ceiling; i++ {
		base *= 2
	}
	base = min(base, ceiling)
	delay := float64(base) * (0.9 + rand.Float64()*0.2)
	if c.timer != nil {
		c.timer.Stop()
	}
	c.timer = time.AfterFunc(time.Duration(min(delay, math.MaxInt64)), c.poll)
}

func (c *Client) poll() {
	c.mu.Lock()
	if c.closed || c.stopped != nil {
		c.mu.Unlock()
		return
	}
	f := c.revalidateLocked()
	c.mu.Unlock()
	<-f.done
	if f.err != nil {
		c.emitError(f.err)
	}
	c.schedule()
}

func (c *Client) readStore(ctx context.Context) (storedState, bool) {
	if c.store == nil {
		return storedState{}, false
	}
	blob, err := c.store.Get(ctx, c.keys.id)
	if err != nil {
		c.debug("couldn't read the stored copy: " + err.Error())
		return storedState{}, false
	}
	if blob == nil {
		return storedState{}, false
	}
	state, ok := c.keys.decodeState(blob)
	if !ok {
		c.debug("ignoring a stored copy that did not decrypt")
		return storedState{}, false
	}
	// The copy is keyed by server and token only. Never serve it past an Env it doesn't match.
	ref, s := c.cfg.reference, state.snapshot
	if ref != "" && ref != s.EnvironmentID && ref != s.Project+"/"+s.Environment {
		c.debug("ignoring a stored copy of " + s.Environment + ": env is " + ref)
		return storedState{}, false
	}
	return state, true
}

func (c *Client) persist(ctx context.Context) {
	if c.store == nil {
		return
	}
	c.mu.RLock()
	var state storedState
	if c.state != nil {
		state = *c.state
	}
	c.mu.RUnlock()
	if state.snapshot.Revision == "" {
		return
	}
	blob, err := c.keys.encodeState(state)
	if err == nil {
		err = c.store.Set(ctx, c.keys.id, blob)
	}
	if err != nil {
		c.debug("couldn't save the stored copy: " + err.Error())
		return
	}
	c.mu.Lock()
	if state.fetchedAt.After(c.persistedAt) {
		c.persistedAt = state.fetchedAt
	}
	c.mu.Unlock()
}

func (c *Client) emitError(err error) {
	c.mu.RLock()
	subs := append([]errorSubscription(nil), c.onErrors...)
	c.mu.RUnlock()
	if len(subs) == 0 {
		c.warn(err.Error())
		return
	}
	for _, sub := range subs {
		c.call(func() { sub.fn(err) }, "An OnError listener")
	}
}

// call runs a listener. A panic in one is logged, as Node logs a throw: on
// the refresh goroutine it would otherwise end the process.
func (c *Client) call(fn func(), who string) {
	defer func() {
		if r := recover(); r != nil {
			c.warn(fmt.Sprintf("%s panicked: %v", who, r))
		}
	}()
	fn()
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
