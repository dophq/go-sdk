package dopbase

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// maxBodyBytes matches the CLI's cap on runtime responses.
const (
	maxBodyBytes      = 4 << 20
	maxErrorBodyBytes = 64 << 10
	maxRetryAfter     = 5 * time.Second
	maxBackoff        = 2 * time.Second
	baseBackoff       = 250 * time.Millisecond
)

type fetchResult struct {
	unchanged bool
	// etag is empty when the server sent none.
	etag      string
	snapshot  runtimeSnapshot
	requestID string
}

// runtimeAPI calls one endpoint: GET /api/v1/runtime/secrets, conditional on
// the last ETag.
type runtimeAPI struct {
	endpoint  string
	baseURL   string
	token     string
	timeout   time.Duration
	retries   int
	userAgent string
	client    *http.Client
}

func newHTTPClient(base *http.Client) *http.Client {
	var client http.Client
	if base != nil {
		client = *base
	}
	// The timeout is set per attempt instead, so it can be told apart from a cancel.
	client.Timeout = 0
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &client
}

func (a *runtimeAPI) fetch(ctx context.Context, etag string) (fetchResult, error) {
	for attempt := 0; ; attempt++ {
		result, err := a.attempt(ctx, etag)
		if err == nil {
			return result, nil
		}
		if attempt >= a.retries || !isAvailabilityError(err) || ctx.Err() != nil {
			return fetchResult{}, err
		}
		delay := backoff(attempt)
		var e *Error
		if errors.As(err, &e) && e.hasRetryAfter {
			if e.retryAfter > maxRetryAfter {
				return fetchResult{}, err
			}
			delay = e.retryAfter
		}
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return fetchResult{}, a.aborted(ctx.Err())
		}
	}
}

func (a *runtimeAPI) attempt(ctx context.Context, etag string) (fetchResult, error) {
	attemptCtx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, a.endpoint, nil)
	if err != nil {
		return fetchResult{}, &Error{kind: ErrConfig, Code: codeHostInvalid, msg: "DOPBASE_SERVER isn't a valid host or URL.", err: err}
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", a.userAgent)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	resp, err := a.client.Do(req)
	if err != nil {
		return fetchResult{}, a.requestError(ctx, attemptCtx, err)
	}
	defer drainAndClose(resp.Body)

	requestID := resp.Header.Get("X-Request-Id")
	responseEtag := resp.Header.Get("ETag")
	switch {
	case resp.StatusCode == http.StatusNotModified:
		return fetchResult{unchanged: true, etag: firstNonEmpty(responseEtag, etag), requestID: requestID}, nil
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return fetchResult{}, &Error{
			Code:      codeRedirect,
			Status:    resp.StatusCode,
			RequestID: requestID,
			msg:       "Dopbase at " + a.baseURL + " answered with a redirect, which the SDK refuses. Check DOPBASE_SERVER.",
		}
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return fetchResult{}, a.statusError(resp, requestID)
	}

	body, err := readLimited(resp, maxBodyBytes)
	if err != nil {
		if errors.Is(err, errTooLarge) {
			return fetchResult{}, responseInvalid("the body is larger than 4 MiB.", requestID, nil)
		}
		return fetchResult{}, a.requestError(ctx, attemptCtx, err)
	}
	snapshot, err := parseEnvelope(body, a.baseURL, requestID)
	if err != nil {
		return fetchResult{}, err
	}
	return fetchResult{etag: responseEtag, snapshot: snapshot, requestID: requestID}, nil
}

// requestError tells a cancel from a timeout by which context ended, since
// the HTTP client reports both as a context error.
func (a *runtimeAPI) requestError(ctx, attemptCtx context.Context, err error) *Error {
	if ctx.Err() != nil {
		return a.aborted(ctx.Err())
	}
	if errors.Is(attemptCtx.Err(), context.DeadlineExceeded) {
		return &Error{
			kind: ErrNetwork,
			Code: codeTimeout,
			msg: fmt.Sprintf("Dopbase at %s didn't answer within %s.\nCheck that DOPBASE_SERVER is right, or raise Options.Timeout.",
				a.baseURL, a.timeout),
			err: err,
		}
	}
	reason := err
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		reason = urlErr.Err
	}
	code := networkCode(reason)
	return &Error{kind: ErrNetwork, Code: code, msg: describeFailure(code, reason, a.baseURL), err: reason}
}

func (a *runtimeAPI) aborted(cause error) *Error {
	return &Error{
		kind: ErrNetwork,
		Code: codeAborted,
		msg:  "The request to Dopbase at " + a.baseURL + " was cancelled.",
		err:  cause,
	}
}

func networkCode(err error) string {
	var (
		verify    *tls.CertificateVerificationError
		authority x509.UnknownAuthorityError
		hostname  x509.HostnameError
		invalid   x509.CertificateInvalidError
		header    tls.RecordHeaderError
		dns       *net.DNSError
	)
	switch {
	case errors.As(err, &verify), errors.As(err, &authority), errors.As(err, &hostname),
		errors.As(err, &invalid), errors.As(err, &header):
		return codeTLS
	case isAny(err, refusedErrnos):
		return codeRefused
	case errors.As(err, &dns):
		return codeDNS
	case isAny(err, resetErrnos), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return codeReset
	default:
		return codeNetwork
	}
}

func isAny(err error, targets []error) bool {
	for _, target := range targets {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// describeFailure: the first line says what happened, the second, when there
// is one, what to do about it.
func describeFailure(code string, reason error, baseURL string) string {
	u, _ := url.Parse(baseURL)
	switch code {
	case codeTLS:
		if isLocalHost(u.Hostname()) {
			return fmt.Sprintf("Couldn't verify the TLS certificate of %s: %v.\nFor local development, use http://%s.", baseURL, reason, u.Host)
		}
		return fmt.Sprintf("Couldn't verify the TLS certificate of %s: %v.\nCheck the server's certificate, or add its CA to the system's trusted certificates.", baseURL, reason)
	case codeRefused:
		return "Nothing is answering at " + baseURL + ".\nCheck that the Dopbase server is running and that DOPBASE_SERVER is right."
	case codeDNS:
		return "Couldn't find the host " + u.Hostname() + ".\nCheck DOPBASE_SERVER."
	case codeReset:
		return "Dopbase at " + baseURL + " closed the connection before answering."
	default:
		return fmt.Sprintf("Couldn't reach Dopbase at %s: %v", baseURL, reason)
	}
}

func (a *runtimeAPI) statusError(resp *http.Response, requestID string) *Error {
	status := resp.StatusCode
	codes := errorCodes(resp)
	code := "HTTP_" + strconv.Itoa(status)
	said := ""
	if len(codes) > 0 {
		code = codes[0][0]
		parts := make([]string, len(codes))
		for i, pair := range codes {
			parts[i] = pair[0] + ": " + pair[1]
		}
		said = " (" + strings.Join(parts, "; ") + ")"
	}
	e := &Error{Code: code, Status: status, RequestID: requestID}
	switch {
	case status == http.StatusUnauthorized:
		e.kind, e.msg = ErrAuth, "Dopbase refused the runner token: it's missing, revoked or expired"+said+"."
	case status == http.StatusForbidden && code == codeScopeInvalid:
		e.kind, e.msg = ErrScope, "The runner token doesn't belong to the environment in DOPBASE_ENV"+said+"."
	case status == http.StatusForbidden && code == codeRunnerRequired:
		e.kind, e.msg = ErrAuth, "Dopbase refused the token: it needs a runner token"+said+"."
	case status == http.StatusForbidden:
		e.kind, e.msg = ErrAuth, "Dopbase refused the runner token access to its environment"+said+"."
	case status == http.StatusNotFound:
		e.kind, e.msg = ErrUnsupportedServer, "Dopbase at "+a.baseURL+
			" has no /api/v1/runtime/secrets. Upgrade the server to a release with the runtime gate, or check DOPBASE_SERVER."
	case status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500:
		e.kind, e.msg = ErrServer, fmt.Sprintf("Dopbase at %s returned %d%s.", a.baseURL, status, said)
		e.retryAfter, e.hasRetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"))
	default:
		e.msg = fmt.Sprintf("Dopbase at %s returned %d%s.", a.baseURL, status, said)
	}
	return e
}

// errorCodes reads the pairs of a Dopbase error body,
// {"error": {"CODE": "message", ...}}, in the order the server wrote them:
// the first one is the error's Code, and a Go map would lose that order.
func errorCodes(resp *http.Response) [][2]string {
	body, err := readLimited(resp, maxErrorBodyBytes)
	if err != nil {
		return nil
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(body, &envelope) != nil {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(envelope["error"]))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	var pairs [][2]string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return pairs
		}
		key, _ := tok.(string)
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return pairs
		}
		if message, ok := jsonString(value); ok {
			pairs = append(pairs, [2]string{key, message})
		}
	}
	return pairs
}

var errTooLarge = errors.New("body too large")

func readLimited(resp *http.Response, limit int64) ([]byte, error) {
	if resp.ContentLength > limit {
		return nil, errTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, errTooLarge
	}
	return body, nil
}

// drainAndClose reads what is left, up to a limit, so the connection can be
// reused.
func drainAndClose(body io.ReadCloser) {
	_, _ = io.Copy(io.Discard, io.LimitReader(body, maxErrorBodyBytes))
	_ = body.Close()
}

func parseRetryAfter(header string) (time.Duration, bool) {
	if header == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseFloat(header, 64); err == nil && !math.IsNaN(seconds) {
		// Capped so a huge value can't overflow; anything past maxRetryAfter
		// means give up anyway.
		return time.Duration(max(0, min(seconds, 86400)) * float64(time.Second)), true
	}
	if at, err := http.ParseTime(header); err == nil {
		return max(0, time.Until(at)), true
	}
	return 0, false
}

// backoff is full jitter on 250 ms, 500 ms, 1 s, … capped at 2 s.
func backoff(attempt int) time.Duration {
	ceiling := baseBackoff << min(attempt, 8)
	return time.Duration(rand.Float64() * float64(min(ceiling, maxBackoff)))
}
