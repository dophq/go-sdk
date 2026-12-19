package dopbase

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func newTestAPI(server http.RoundTripper, retries int) *runtimeAPI {
	return &runtimeAPI{
		endpoint:  "https://acme.dopbase.dev/api/v1/runtime/secrets",
		baseURL:   "https://acme.dopbase.dev",
		token:     testToken,
		timeout:   5 * time.Second,
		retries:   retries,
		userAgent: "dopbase-go/test",
		client:    newHTTPClient(&http.Client{Transport: server}),
	}
}

func TestFetchSendsTheTokenAndParsesA200(t *testing.T) {
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
		return ok("rev-1", "A", "1"), nil
	}}
	result, err := newTestAPI(server, 0).fetch(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	req := server.request(1)
	if got := req.Header.Get("Authorization"); got != "Bearer "+testToken {
		t.Errorf("Authorization = %q", got)
	}
	if req.Header.Get("If-None-Match") != "" {
		t.Errorf("sent If-None-Match without an ETag")
	}
	if result.unchanged || result.etag != `"rev-1"` || result.requestID != "req-rev-1" ||
		result.snapshot.Revision != "rev-1" || len(result.snapshot.Entries) != 1 {
		t.Errorf("result = %+v", result)
	}
}

func TestFetchSendsIfNoneMatchAndReadsA304(t *testing.T) {
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
		return response(http.StatusNotModified, nil), nil
	}}
	result, err := newTestAPI(server, 0).fetch(context.Background(), `"rev-1"`)
	if err != nil {
		t.Fatal(err)
	}
	if got := server.request(1).Header.Get("If-None-Match"); got != `"rev-1"` {
		t.Errorf("If-None-Match = %q", got)
	}
	// The server sent no ETag with the 304, so the one sent stays current.
	if !result.unchanged || result.etag != `"rev-1"` {
		t.Errorf("result = %+v", result)
	}
}

func TestFetchMapsRefusalsToTheirKind(t *testing.T) {
	cases := []struct {
		status int
		body   []byte
		kind   error
		code   string
		says   string
	}{
		{401, errorBody("TOKEN_REVOKED", "Token revoked"), ErrAuth, "TOKEN_REVOKED", "it's missing, revoked or expired (TOKEN_REVOKED: Token revoked)."},
		{403, errorBody(codeRunnerRequired, "Use a runner token"), ErrAuth, codeRunnerRequired, "it needs a runner token"},
		{403, errorBody("FORBIDDEN", "No"), ErrAuth, "FORBIDDEN", "access to its environment"},
		{403, errorBody(codeScopeInvalid, "Wrong env"), ErrScope, codeScopeInvalid, "doesn't belong to the environment in DOPBASE_ENV"},
		{404, []byte("not found"), ErrUnsupportedServer, "HTTP_404", "has no /api/v1/runtime/secrets"},
	}
	for _, tc := range cases {
		server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
			return response(tc.status, tc.body, "X-Request-Id", "req-9"), nil
		}}
		_, err := newTestAPI(server, 2).fetch(context.Background(), "")
		e := asError(t, err)
		if !errors.Is(err, tc.kind) || e.Code != tc.code || e.Status != tc.status || e.RequestID != "req-9" ||
			!strings.Contains(e.Error(), tc.says) || server.count() != 1 {
			t.Errorf("%d %s: got %v (code %s, %d requests)", tc.status, tc.code, err, e.Code, server.count())
		}
	}
}

func TestFetchTakesTheFirstErrorCodeTheServerWrote(t *testing.T) {
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
		body := []byte(`{"success":false,"error":{"ZETA_FIRST":"first","ALPHA_SECOND":"second"}}`)
		return response(http.StatusBadRequest, body), nil
	}}
	_, err := newTestAPI(server, 0).fetch(context.Background(), "")
	e := asError(t, err)
	if e.Code != "ZETA_FIRST" || !strings.HasSuffix(e.Error(), "(ZETA_FIRST: first; ALPHA_SECOND: second).") {
		t.Errorf("code = %s, message = %q", e.Code, e.Error())
	}
}

func TestFetchRetriesA5xxThenSucceeds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(n int, _ *http.Request) (*http.Response, error) {
			if n == 1 {
				return response(http.StatusBadGateway, nil), nil
			}
			return ok("rev-1"), nil
		}}
		if _, err := newTestAPI(server, 2).fetch(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		if server.count() != 2 {
			t.Errorf("requests = %d, want 2", server.count())
		}
	})
}

func TestFetchStopsRetryingAfterRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
			return response(http.StatusServiceUnavailable, nil), nil
		}}
		_, err := newTestAPI(server, 2).fetch(context.Background(), "")
		if !errors.Is(err, ErrServer) || server.count() != 3 {
			t.Errorf("err = %v, requests = %d, want 3", err, server.count())
		}
	})
}

func TestFetchGivesUpAtOnceWhenRetryAfterIsLong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
			return response(http.StatusTooManyRequests, nil, "Retry-After", "30"), nil
		}}
		_, err := newTestAPI(server, 2).fetch(context.Background(), "")
		if e := asError(t, err); e.Code != "HTTP_429" || server.count() != 1 {
			t.Errorf("code = %s, requests = %d", e.Code, server.count())
		}
	})
}

func TestFetchWaitsAShortRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(n int, _ *http.Request) (*http.Response, error) {
			if n == 1 {
				return response(http.StatusTooManyRequests, nil, "Retry-After", "3"), nil
			}
			return ok("rev-1"), nil
		}}
		if _, err := newTestAPI(server, 2).fetch(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		if waited := server.times[1].Sub(server.times[0]); waited != 3*time.Second {
			t.Errorf("waited %s, want 3s", waited)
		}
	})
}

func TestFetchRefusesRedirects(t *testing.T) {
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
		return response(http.StatusFound, nil, "Location", "https://elsewhere.example/steal"), nil
	}}
	_, err := newTestAPI(server, 0).fetch(context.Background(), "")
	if e := asError(t, err); e.Code != codeRedirect || e.Status != http.StatusFound || server.count() != 1 {
		t.Errorf("code = %s, status = %d, requests = %d", e.Code, e.Status, server.count())
	}
}

func TestFetchRefusesABodyOver4MiB(t *testing.T) {
	big := bytes.Repeat([]byte("x"), maxBodyBytes+1)
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
		resp := response(http.StatusOK, big)
		resp.ContentLength = -1 // as with a chunked body, so the read limit has to catch it
		return resp, nil
	}}
	_, err := newTestAPI(server, 0).fetch(context.Background(), "")
	if e := asError(t, err); e.Code != codeResponse || !strings.Contains(e.Error(), "larger than 4 MiB") {
		t.Errorf("got %v", err)
	}
}

func TestFetchRefusesABodyThatIsNotTheEnvelope(t *testing.T) {
	for body, says := range map[string]string{
		"<html>console</html>":        "the body is not JSON",
		`{"success":false,"data":{}}`: "success is not true",
		`{"Success":true,"data":{}}`:  "success is not true",
	} {
		server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
			return response(http.StatusOK, []byte(body)), nil
		}}
		_, err := newTestAPI(server, 0).fetch(context.Background(), "")
		if !errors.Is(err, ErrValidation) || !strings.Contains(err.Error(), says) {
			t.Errorf("%s: got %v", body, err)
		}
	}
}

func TestFetchTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(_ int, req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}}
		_, err := newTestAPI(server, 0).fetch(context.Background(), "")
		e := asError(t, err)
		if e.Code != codeTimeout || !errors.Is(err, ErrNetwork) ||
			e.Error() != "Dopbase at https://acme.dopbase.dev didn't answer within 5s.\nCheck that DOPBASE_SERVER is right, or raise Options.Timeout." {
			t.Errorf("got %q (%s)", e.Error(), e.Code)
		}
	})
}

func TestFetchReportsACancelAsAbortedWithoutRetrying(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		server := &fakeServer{handle: func(_ int, req *http.Request) (*http.Response, error) {
			cancel()
			<-req.Context().Done()
			return nil, req.Context().Err()
		}}
		_, err := newTestAPI(server, 2).fetch(ctx, "")
		e := asError(t, err)
		if e.Code != codeAborted || !errors.Is(err, context.Canceled) || server.count() != 1 {
			t.Errorf("code = %s, err = %v, requests = %d", e.Code, err, server.count())
		}
		if isAvailabilityError(err) {
			t.Errorf("a cancel must not count as an outage")
		}
	})
}

func TestFetchSaysWhyTheRequestFailed(t *testing.T) {
	cases := []struct {
		err   error
		code  string
		lines []string
	}{
		{&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, codeRefused, []string{
			"Nothing is answering at https://acme.dopbase.dev.",
			"Check that the Dopbase server is running and that DOPBASE_SERVER is right.",
		}},
		{&net.DNSError{Err: "no such host", Name: "acme.dopbase.dev"}, codeDNS, []string{
			"Couldn't find the host acme.dopbase.dev.",
			"Check DOPBASE_SERVER.",
		}},
		{&net.OpError{Op: "read", Err: syscall.ECONNRESET}, codeReset, []string{
			"Dopbase at https://acme.dopbase.dev closed the connection before answering.",
		}},
		{io.ErrUnexpectedEOF, codeReset, []string{
			"Dopbase at https://acme.dopbase.dev closed the connection before answering.",
		}},
		{x509.UnknownAuthorityError{}, codeTLS, []string{
			"Couldn't verify the TLS certificate of https://acme.dopbase.dev: x509: certificate signed by unknown authority.",
			"Check the server's certificate, or add its CA to the system's trusted certificates.",
		}},
		{errors.New("proxy said no"), codeNetwork, []string{
			"Couldn't reach Dopbase at https://acme.dopbase.dev: proxy said no",
		}},
	}
	for _, tc := range cases {
		server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) { return nil, tc.err }}
		_, err := newTestAPI(server, 0).fetch(context.Background(), "")
		e := asError(t, err)
		if e.Code != tc.code || e.Error() != strings.Join(tc.lines, "\n") || !errors.Is(err, tc.err) {
			t.Errorf("%v: got code %s, message %q", tc.err, e.Code, e.Error())
		}
	}
}

func TestFetchReportsAnUntrustedCertificateFromARealServer(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer ts.Close()
	api := newTestAPI(nil, 0)
	api.client = newHTTPClient(nil)
	api.endpoint = ts.URL + runtimePath
	_, err := api.fetch(context.Background(), "")
	if e := asError(t, err); e.Code != codeTLS {
		t.Errorf("code = %s (%v)", e.Code, err)
	}
}

func TestFetchReportsARefusedConnectionFromARealSocket(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	api := newTestAPI(nil, 0)
	api.client = newHTTPClient(nil)
	api.endpoint = "http://" + addr + runtimePath
	_, err = api.fetch(context.Background(), "")
	if e := asError(t, err); e.Code != codeRefused {
		t.Errorf("code = %s (%v)", e.Code, err)
	}
}

func TestNewHTTPClientLeavesTheCallersClientAlone(t *testing.T) {
	base := &http.Client{Timeout: time.Minute}
	_ = newHTTPClient(base)
	if base.CheckRedirect != nil || base.Timeout != time.Minute {
		t.Errorf("the caller's client was changed")
	}
}
