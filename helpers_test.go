package dopbase

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"
)

const testToken = "dbs_abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"

// cleanEnv unsets every variable the SDK reads, so the developer's own
// environment can't leak into a test.
func cleanEnv(t *testing.T) {
	t.Helper()
	for _, name := range append([]string{
		"DOPBASE_SERVER", "DOPBASE_TOKEN", "DOPBASE_ENV", "DOPBASE_CACHE_DIR",
		"DOPBASE_HOST", "DOPBASE_URL", "DEBUG",
	}, serverlessEnv...) {
		t.Setenv(name, "")
	}
	taken.Lock()
	saved := taken.values
	taken.values = map[string]string{}
	taken.Unlock()
	t.Cleanup(func() {
		taken.Lock()
		taken.values = saved
		taken.Unlock()
	})
}

// fakeServer answers requests in memory. handle gets the request number,
// counting from 1.
type fakeServer struct {
	mu       sync.Mutex
	requests []*http.Request
	times    []time.Time
	handle   func(n int, req *http.Request) (*http.Response, error)
}

func (s *fakeServer) RoundTrip(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	s.requests = append(s.requests, req)
	s.times = append(s.times, time.Now())
	n := len(s.requests)
	s.mu.Unlock()
	resp, err := s.handle(n, req)
	if resp != nil {
		resp.Request = req
	}
	return resp, err
}

func (s *fakeServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func (s *fakeServer) request(n int) *http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests[n-1]
}

func snapshotBody(revision string, entries ...string) []byte {
	type entry struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	list := []entry{}
	for i := 0; i+1 < len(entries); i += 2 {
		list = append(list, entry{entries[i], entries[i+1]})
	}
	body, _ := json.Marshal(map[string]any{
		"success": true,
		"message": "RUNTIME_SECRETS_FETCHED",
		"data": map[string]any{
			"projectId":     "prj_1",
			"project":       "shop",
			"environment":   "production",
			"environmentId": "env_1",
			"revision":      revision,
			"entries":       list,
		},
	})
	return body
}

func response(status int, body []byte, header ...string) *http.Response {
	h := http.Header{}
	for i := 0; i+1 < len(header); i += 2 {
		h.Set(header[i], header[i+1])
	}
	return &http.Response{
		StatusCode:    status,
		Header:        h,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

// ok answers 200 with entries and the revision as the ETag.
func ok(revision string, entries ...string) *http.Response {
	return response(http.StatusOK, snapshotBody(revision, entries...), "ETag", `"`+revision+`"`, "X-Request-Id", "req-"+revision)
}

func notModified(req *http.Request) *http.Response {
	return response(http.StatusNotModified, nil, "ETag", req.Header.Get("If-None-Match"))
}

func errorBody(code, message string) []byte {
	body, _ := json.Marshal(map[string]any{"success": false, "error": map[string]string{code: message}})
	return body
}

type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func (l *logBuffer) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// newTestClient returns a client on server, with no stored copy unless opts
// sets one, and its log.
func newTestClient(t *testing.T, server *fakeServer, opts Options) (*Client, *logBuffer) {
	t.Helper()
	logs := &logBuffer{}
	if opts.Server == "" {
		opts.Server = "https://acme.dopbase.dev"
	}
	if opts.Token == "" {
		opts.Token = testToken
	}
	if opts.Fallback == nil {
		opts.Fallback = NoFallback
	}
	if opts.Refresh == RefreshAuto {
		opts.Refresh = RefreshOnce
	}
	opts.HTTPClient = &http.Client{Transport: server}
	opts.Logger = logs.logger()
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, logs
}

func mustLoad(t *testing.T, c *Client) {
	t.Helper()
	if err := c.Load(context.Background()); err != nil {
		t.Fatalf("Load: %v", err)
	}
}

func asError(t *testing.T, err error) *Error {
	t.Helper()
	e, ok := err.(*Error)
	if !ok {
		t.Fatalf("got %T (%v), want *dopbase.Error", err, err)
	}
	return e
}
