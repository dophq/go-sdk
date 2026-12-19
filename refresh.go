package dopbase

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"time"
)

const (
	maxPollBackoff = 30 * time.Minute
	// A 304 only moves fetchedAt, which poll mode reads only for
	// FallbackMaxAge, so writing the copy hourly is enough.
	pollPersistUnchanged = time.Hour
)

// flight is one request shared by every caller that asks while it runs.
type flight struct {
	done chan struct{}
	err  error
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
