// Package dopbasetest serves Dopbase values from memory, for testing code that
// uses a dopbase.Client. The values go through the real response handling,
// Validate and change events, with no network.
//
//	client := dopbasetest.New(map[string]string{"FLAG": "off"})
//	_ = client.Load(ctx)
//	_ = client.Set(ctx, map[string]string{"FLAG": "on"}) // OnChange runs before Set returns
package dopbasetest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	dopbase "github.com/dophq/go-sdk"
)

// Options sets up the fake server. All fields are optional.
type Options struct {
	Project     string
	Environment string
	Validate    func(values map[string]string) error
	Defaults    map[string]string
}

// Client is a dopbase.Client backed by an in-memory fake server.
type Client struct {
	*dopbase.Client
	server *fakeServer
}

const environmentID = "env_000000"

// New returns a Client that isn't loaded yet; call Load as with a real one.
// It panics if given more than one Options, like a bad call in a test should.
func New(values map[string]string, opts ...Options) *Client {
	if len(opts) > 1 {
		panic("dopbasetest.New takes at most one Options")
	}
	var o Options
	if len(opts) == 1 {
		o = opts[0]
	}
	server := &fakeServer{
		values:      copyValues(values),
		revision:    1,
		project:     firstNonEmpty(o.Project, "test-project"),
		environment: firstNonEmpty(o.Environment, "test"),
	}
	client, err := dopbase.New(dopbase.Options{
		Server:     "http://localhost",
		Token:      "dbs_" + strings.Repeat("t", 43),
		Env:        environmentID,
		Refresh:    dopbase.RefreshOnce,
		Fallback:   dopbase.NoFallback,
		HTTPClient: &http.Client{Transport: server},
		Validate:   o.Validate,
		Defaults:   o.Defaults,
	})
	if err != nil {
		// The options above are fixed and valid; this would be a bug in the SDK.
		panic(err)
	}
	return &Client{Client: client, server: server}
}

// Set replaces every value. If the client is loaded, it refreshes, so
// OnChange listeners run before Set returns.
func (c *Client) Set(ctx context.Context, values map[string]string) error {
	c.server.set(values)
	if _, loaded := c.Snapshot(); !loaded {
		return nil
	}
	_, err := c.Refresh(ctx)
	return err
}

type fakeServer struct {
	mu          sync.Mutex
	values      map[string]string
	revision    int
	project     string
	environment string
}

func (s *fakeServer) set(values map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values = copyValues(values)
	s.revision++
}

func (s *fakeServer) RoundTrip(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	revision := "test-" + strconv.Itoa(s.revision)
	etag := `"` + revision + `"`
	header := http.Header{"Etag": {etag}}
	if req.Header.Get("If-None-Match") == etag {
		return &http.Response{StatusCode: http.StatusNotModified, Header: header, Body: http.NoBody, Request: req}, nil
	}
	type entry struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	entries := make([]entry, 0, len(s.values))
	for k, v := range s.values {
		entries = append(entries, entry{k, v})
	}
	body, err := json.Marshal(map[string]any{
		"success": true,
		"message": "RUNTIME_SECRETS_FETCHED",
		"data": map[string]any{
			"projectId":     "prj_test",
			"project":       s.project,
			"environment":   s.environment,
			"environmentId": environmentID,
			"revision":      revision,
			"entries":       entries,
		},
	})
	if err != nil {
		return nil, err
	}
	header.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode:    http.StatusOK,
		Header:        header,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}, nil
}

func copyValues(values map[string]string) map[string]string {
	out := make(map[string]string, len(values))
	for k, v := range values {
		out[k] = v
	}
	return out
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
