package dopbase

import (
	"fmt"
)

type changeSubscription struct {
	id   int
	keys map[string]bool
	fn   func(values map[string]string, changes ChangeSet)
}

type errorSubscription struct {
	id int
	fn func(error)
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

// ChangeSet names the keys a refresh added, changed or removed. It holds key
// names only, never values. Each list is sorted.
type ChangeSet struct {
	Added   []string
	Changed []string
	Removed []string
}

func (c ChangeSet) empty() bool {
	return len(c.Added)+len(c.Changed)+len(c.Removed) == 0
}

func (c ChangeSet) touches(keys map[string]bool) bool {
	for _, list := range [][]string{c.Added, c.Changed, c.Removed} {
		for _, key := range list {
			if keys[key] {
				return true
			}
		}
	}
	return false
}

func diffValues(before, after map[string]string) ChangeSet {
	var changes ChangeSet
	for _, key := range sortedKeys(after) {
		old, ok := before[key]
		switch {
		case !ok:
			changes.Added = append(changes.Added, key)
		case old != after[key]:
			changes.Changed = append(changes.Changed, key)
		}
	}
	for _, key := range sortedKeys(before) {
		if _, ok := after[key]; !ok {
			changes.Removed = append(changes.Removed, key)
		}
	}
	return changes
}
