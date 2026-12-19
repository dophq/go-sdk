package dopbase

import (
	"context"
	"errors"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestLoadFetchesOnceAndReadsFromMemory(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
		return ok("r1", "DATABASE_URL", "postgres://db", "EMPTY", ""), nil
	}}
	client, _ := newTestClient(t, server, Options{})
	mustLoad(t, client)
	mustLoad(t, client)

	if server.count() != 1 {
		t.Errorf("requests = %d, want 1", server.count())
	}
	if client.Get("DATABASE_URL") != "postgres://db" || client.Get("MISSING") != "" {
		t.Errorf("Get: %q %q", client.Get("DATABASE_URL"), client.Get("MISSING"))
	}
	if value, set := client.Lookup("EMPTY"); value != "" || !set || client.Has("MISSING") {
		t.Errorf("Lookup(EMPTY) = %q, %v; Has(MISSING) = %v", value, set, client.Has("MISSING"))
	}
	if !reflect.DeepEqual(client.All(), map[string]string{"DATABASE_URL": "postgres://db", "EMPTY": ""}) {
		t.Errorf("All = %v", client.All())
	}
}

func TestAllReturnsACopy(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) { return ok("r1", "A", "1"), nil }}
	client, _ := newTestClient(t, server, Options{})
	mustLoad(t, client)
	client.All()["A"] = "changed"
	if client.Get("A") != "1" {
		t.Errorf("changing All's map changed the client")
	}
}

func TestRequireSaysWhatIsMissing(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) { return ok("r1", "A", "1"), nil }}
	client, _ := newTestClient(t, server, Options{})

	if _, err := client.Require("A"); !errors.Is(err, ErrNotLoaded) {
		t.Errorf("before Load: %v", err)
	}
	mustLoad(t, client)
	if value, err := client.Require("A"); value != "1" || err != nil {
		t.Errorf("Require(A) = %q, %v", value, err)
	}
	_, err := client.Require("B")
	if !errors.Is(err, ErrKeyMissing) || err.Error() != `B isn't set in "production".` {
		t.Errorf("Require(B): %v", err)
	}
}

func TestConcurrentLoadsShareOneRequest(t *testing.T) {
	cleanEnv(t)
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
			time.Sleep(time.Second)
			return ok("r1", "A", "1"), nil
		}}
		client, _ := newTestClient(t, server, Options{})
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() { mustLoad(t, client) })
		}
		wg.Wait()
		if server.count() != 1 {
			t.Errorf("requests = %d, want 1", server.count())
		}
	})
}

func TestACancelledLoadDoesntFailOtherCallers(t *testing.T) {
	cleanEnv(t)
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(_ int, req *http.Request) (*http.Response, error) {
			select {
			case <-time.After(time.Second):
				return ok("r1", "A", "1"), nil
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
		}}
		client, _ := newTestClient(t, server, Options{})
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()

		var other error
		done := make(chan struct{})
		go func() { other = client.Load(context.Background()); close(done) }()
		err := client.Load(ctx)
		<-done

		if e := asError(t, err); e.Code != codeAborted || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("cancelled caller: %v", err)
		}
		if other != nil || client.Get("A") != "1" {
			t.Errorf("other caller: %v, A = %q", other, client.Get("A"))
		}
	})
}

func TestDefaultsFillOnlyKeysTheServerLacks(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) { return ok("r1", "PORT", "9090"), nil }}
	client, _ := newTestClient(t, server, Options{Defaults: map[string]string{"PORT": "3000", "REGION": "eu"}})
	mustLoad(t, client)
	if client.Get("PORT") != "9090" || client.Get("REGION") != "eu" {
		t.Errorf("PORT = %q, REGION = %q", client.Get("PORT"), client.Get("REGION"))
	}
}

func TestLoadSendsTheUserAgent(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) { return ok("r1"), nil }}
	client, _ := newTestClient(t, server, Options{})
	mustLoad(t, client)
	if ua := server.request(1).Header.Get("User-Agent"); !strings.HasPrefix(ua, "dopbase-go/"+Version+" go/1.") {
		t.Errorf("User-Agent = %q", ua)
	}
}

func TestValidateRejectsTheFirstLoadWithKeyNamesOnly(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
		return ok("r1", "PORT", "not-a-port", "DATABASE_URL", "secret-dsn"), nil
	}}
	client, _ := newTestClient(t, server, Options{Validate: func(map[string]string) error {
		return Issues{{Key: "PORT", Message: "must be a number"}, {Key: "API_KEY", Message: "is required"}}
	}})
	err := client.Load(context.Background())
	e := asError(t, err)
	want := strings.Join([]string{
		`The secrets in "production" didn't pass Validate:`,
		"  - PORT: must be a number",
		"  - API_KEY: is required",
		"Fix them in Dopbase, or change Validate.",
	}, "\n")
	if e.Error() != want || e.Code != codeSchema || !errors.Is(err, ErrValidation) || len(e.Issues) != 2 {
		t.Errorf("got %q (%s, %d issues)", e.Error(), e.Code, len(e.Issues))
	}
	if strings.Contains(e.Error(), "not-a-port") || strings.Contains(e.Error(), "secret-dsn") {
		t.Errorf("a value leaked")
	}
	if _, loaded := client.Snapshot(); loaded {
		t.Errorf("values that failed Validate were kept")
	}
}

func TestValidateTurnsAPlainErrorIntoOneIssue(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) { return ok("r1"), nil }}
	cause := errors.New("PORT is required")
	client, _ := newTestClient(t, server, Options{Validate: func(map[string]string) error { return cause }})
	err := client.Load(context.Background())
	e := asError(t, err)
	if !reflect.DeepEqual(e.Issues, []Issue{{Message: "PORT is required"}}) || !errors.Is(err, cause) {
		t.Errorf("issues = %+v, err = %v", e.Issues, err)
	}
}

func TestLoadEnvLoadsOnceAndInjects(t *testing.T) {
	cleanEnv(t)
	t.Setenv("LOADENV_GREETING", "")
	_ = os.Unsetenv("LOADENV_GREETING")
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
		return ok("r1", "LOADENV_GREETING", "hi"), nil
	}}
	err := LoadEnv(context.Background(), Options{
		Server: "acme.dopbase.dev", Token: testToken, Fallback: NoFallback,
		HTTPClient: &http.Client{Transport: server},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("LOADENV_GREETING"); got != "hi" {
		t.Errorf("LOADENV_GREETING = %q", got)
	}
}
