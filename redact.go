package dopbase

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
)

// redactedToken is how the token appears anywhere a person could read it.
const redactedToken = "dbs_***"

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
	return redactedToken
}

func formatRedacted(f fmt.State, verb rune, text string) {
	if verb == 'q' {
		text = strconv.Quote(text)
	}
	_, _ = f.Write([]byte(text))
}

// String names the client by its server and never shows the token.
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
		c.cfg.baseURL, redactedToken, environment, len(c.values))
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
