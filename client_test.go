package dopbase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// --- reading values ---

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

// --- Validate ---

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

// --- poll ---

func pollClient(t *testing.T, server *fakeServer, opts Options) (*Client, *logBuffer) {
	opts.Refresh = RefreshPoll
	return newTestClient(t, server, opts)
}

func TestPollChecksWithTheETagAndReportsChangesByKey(t *testing.T) {
	cleanEnv(t)
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(n int, req *http.Request) (*http.Response, error) {
			switch n {
			case 1:
				return ok("r1", "A", "1", "B", "1"), nil
			case 2:
				return notModified(req), nil
			default:
				return ok("r2", "A", "2", "C", "1"), nil
			}
		}}
		client, _ := pollClient(t, server, Options{Interval: time.Minute})
		var all, onlyB []ChangeSet
		client.OnChange(func(_ map[string]string, ch ChangeSet) { all = append(all, ch) })
		client.OnChange(func(_ map[string]string, ch ChangeSet) { onlyB = append(onlyB, ch) }, "D")
		mustLoad(t, client)

		time.Sleep(2*time.Minute + 30*time.Second)
		synctest.Wait()

		if got := server.request(2).Header.Get("If-None-Match"); got != `"r1"` {
			t.Errorf("second check sent If-None-Match %q", got)
		}
		want := []ChangeSet{{Added: []string{"C"}, Changed: []string{"A"}, Removed: []string{"B"}}}
		if !reflect.DeepEqual(all, want) || len(onlyB) != 0 {
			t.Errorf("changes = %+v, keyed listener got %d", all, len(onlyB))
		}
		if client.Get("A") != "2" {
			t.Errorf("A = %q", client.Get("A"))
		}
	})
}

func TestPollStopsOnceTheTokenIsRevokedAndKeepsTheValues(t *testing.T) {
	cleanEnv(t)
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(n int, _ *http.Request) (*http.Response, error) {
			if n == 1 {
				return ok("r1", "A", "1"), nil
			}
			return response(http.StatusUnauthorized, errorBody("TOKEN_REVOKED", "revoked")), nil
		}}
		client, _ := pollClient(t, server, Options{Interval: time.Minute})
		var reported []error
		client.OnError(func(err error) { reported = append(reported, err) })
		mustLoad(t, client)

		time.Sleep(time.Hour)
		synctest.Wait()

		if server.count() != 2 {
			t.Errorf("requests = %d, want 2", server.count())
		}
		snapshot, _ := client.Snapshot()
		if client.Get("A") != "1" || !snapshot.Stale || len(reported) != 1 || !errors.Is(reported[0], ErrAuth) {
			t.Errorf("A = %q, stale = %v, reported = %v", client.Get("A"), snapshot.Stale, reported)
		}
		if _, err := client.Refresh(context.Background()); !errors.Is(err, ErrAuth) || server.count() != 2 {
			t.Errorf("Refresh after revoke: %v (%d requests)", err, server.count())
		}
	})
}

func TestPollBacksOffAfterAFailureAndRecovers(t *testing.T) {
	cleanEnv(t)
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(n int, req *http.Request) (*http.Response, error) {
			switch n {
			case 1:
				return ok("r1"), nil
			case 2:
				return response(http.StatusServiceUnavailable, nil), nil
			default:
				return notModified(req), nil
			}
		}}
		client, _ := pollClient(t, server, Options{Interval: time.Minute, Retries: NoRetries})
		client.OnError(func(error) {})
		mustLoad(t, client)

		time.Sleep(5 * time.Minute)
		synctest.Wait()

		gaps := []time.Duration{}
		for i := 1; i < server.count(); i++ {
			gaps = append(gaps, server.times[i].Sub(server.times[i-1]))
		}
		// 1m after the load, 2m after the failure, then 1m again: each ±10%.
		within := func(got, want time.Duration) bool { return got >= want*9/10 && got < want*11/10 }
		if len(gaps) < 3 || !within(gaps[0], time.Minute) || !within(gaps[1], 2*time.Minute) || !within(gaps[2], time.Minute) {
			t.Errorf("gaps = %v", gaps)
		}
	})
}

func TestPollBacksOffTo30MinutesWhileTheServerIsDown(t *testing.T) {
	cleanEnv(t)
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(n int, _ *http.Request) (*http.Response, error) {
			if n == 1 {
				return ok("r1"), nil
			}
			return response(http.StatusServiceUnavailable, nil), nil
		}}
		client, _ := pollClient(t, server, Options{Retries: NoRetries})
		client.OnError(func(error) {})
		mustLoad(t, client)

		time.Sleep(4 * time.Hour)
		synctest.Wait()

		last := server.times[server.count()-1].Sub(server.times[server.count()-2])
		first := server.times[1].Sub(server.times[0])
		if first < 270*time.Second || first >= 330*time.Second || last < 27*time.Minute || last >= 33*time.Minute {
			t.Errorf("first gap %s (want ~5m), last gap %s (want ~30m)", first, last)
		}
	})
}

type countingStore struct {
	*MemoryStore
	mu   sync.Mutex
	sets int
}

func (s *countingStore) Set(ctx context.Context, key string, value []byte) error {
	s.mu.Lock()
	s.sets++
	s.mu.Unlock()
	return s.MemoryStore.Set(ctx, key, value)
}

func TestPollWritesTheStoredCopyOnChangesNotOnEvery304(t *testing.T) {
	cleanEnv(t)
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(n int, req *http.Request) (*http.Response, error) {
			if n == 1 {
				return ok("r1", "A", "1"), nil
			}
			if n == 5 {
				return ok("r2", "A", "2"), nil
			}
			return notModified(req), nil
		}}
		store := &countingStore{MemoryStore: NewMemoryStore()}
		client, _ := pollClient(t, server, Options{Interval: time.Minute, Fallback: store})
		mustLoad(t, client)

		time.Sleep(4*time.Minute + 30*time.Second)
		synctest.Wait()

		if server.count() != 5 || store.sets != 2 {
			t.Errorf("requests = %d, writes = %d; want 5 requests, 2 writes", server.count(), store.sets)
		}
	})
}

func TestPollKeepsOldValuesWhenNewOnesFailValidateWithoutDownloadingThemAgain(t *testing.T) {
	cleanEnv(t)
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(n int, req *http.Request) (*http.Response, error) {
			if n == 1 {
				return ok("r1", "PORT", "3000"), nil
			}
			if req.Header.Get("If-None-Match") == `"r2"` {
				return notModified(req), nil
			}
			return ok("r2", "PORT", "oops"), nil
		}}
		client, _ := pollClient(t, server, Options{Interval: time.Minute, Validate: func(v map[string]string) error {
			if v["PORT"] == "oops" {
				return Issues{{Key: "PORT", Message: "must be a number"}}
			}
			return nil
		}})
		var reported []error
		client.OnError(func(err error) { reported = append(reported, err) })
		mustLoad(t, client)

		time.Sleep(2*time.Minute + 30*time.Second)
		synctest.Wait()

		snapshot, _ := client.Snapshot()
		if client.Get("PORT") != "3000" || !snapshot.Stale || len(reported) != 1 {
			t.Errorf("PORT = %q, stale = %v, reported = %d", client.Get("PORT"), snapshot.Stale, len(reported))
		}
		if got := server.request(3).Header.Get("If-None-Match"); got != `"r2"` {
			t.Errorf("third check sent If-None-Match %q, want the rejected revision", got)
		}
		if _, err := client.Refresh(context.Background()); !errors.Is(err, ErrValidation) {
			t.Errorf("Refresh = %v, want the Validate error", err)
		}
	})
}

func TestPollStopsOnClose(t *testing.T) {
	cleanEnv(t)
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(_ int, req *http.Request) (*http.Response, error) {
			if req.Header.Get("If-None-Match") != "" {
				return notModified(req), nil
			}
			return ok("r1", "A", "1"), nil
		}}
		client, _ := pollClient(t, server, Options{Interval: time.Minute})
		mustLoad(t, client)
		time.Sleep(90 * time.Second)
		_ = client.Close()
		time.Sleep(time.Hour)
		synctest.Wait()

		if server.count() != 2 {
			t.Errorf("requests = %d, want 2", server.count())
		}
		if client.Get("A") != "1" {
			t.Errorf("values aren't readable after Close")
		}
		if err := client.Load(context.Background()); !errors.Is(err, ErrClosed) {
			t.Errorf("Load after Close = %v", err)
		}
	})
}

func TestAListenerCanCallRefresh(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(n int, req *http.Request) (*http.Response, error) {
		if n == 2 {
			return ok("r2", "A", "2"), nil
		}
		if req.Header.Get("If-None-Match") != "" {
			return notModified(req), nil
		}
		return ok("r1", "A", "1"), nil
	}}
	client, _ := newTestClient(t, server, Options{})
	mustLoad(t, client)
	var inner error
	client.OnChange(func(map[string]string, ChangeSet) {
		_, inner = client.Refresh(context.Background())
	})
	done := make(chan error, 1)
	go func() { _, err := client.Refresh(context.Background()); done <- err }()
	select {
	case err := <-done:
		if err != nil || inner != nil || server.count() != 3 {
			t.Errorf("outer %v, inner %v, requests %d", err, inner, server.count())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Refresh from a listener deadlocked")
	}
}

func TestAPanickingListenerIsLoggedNotFatal(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(n int, _ *http.Request) (*http.Response, error) {
		return ok(fmt.Sprintf("r%d", n), "A", fmt.Sprint(n)), nil
	}}
	client, logs := newTestClient(t, server, Options{})
	mustLoad(t, client)
	client.OnChange(func(map[string]string, ChangeSet) { panic("listener bug") })
	if _, err := client.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "An OnChange listener panicked: listener bug") {
		t.Errorf("log = %s", logs)
	}
}

// --- ttl ---

func ttlClient(t *testing.T, server *fakeServer, opts Options) (*Client, *logBuffer) {
	opts.Refresh = RefreshTTL
	opts.TTL = time.Minute
	return newTestClient(t, server, opts)
}

func TestTTLTrustsValuesInsideTTLThenWaitsForTheCheck(t *testing.T) {
	cleanEnv(t)
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(n int, req *http.Request) (*http.Response, error) {
			if n == 1 {
				return ok("r1", "A", "1"), nil
			}
			return ok("r2", "A", "2"), nil
		}}
		client, _ := ttlClient(t, server, Options{})
		mustLoad(t, client)
		time.Sleep(59 * time.Second)
		mustLoad(t, client)
		if server.count() != 1 {
			t.Fatalf("checked inside ttl: %d requests", server.count())
		}
		time.Sleep(2 * time.Second)
		mustLoad(t, client)
		if server.count() != 2 || client.Get("A") != "2" {
			t.Errorf("after ttl: %d requests, A = %q", server.count(), client.Get("A"))
		}
	})
}

func TestTTLKeepsServingWhenTheCheckFailsAndWaitsATTLBeforeCheckingAgain(t *testing.T) {
	cleanEnv(t)
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(n int, _ *http.Request) (*http.Response, error) {
			if n == 1 {
				return ok("r1", "A", "1"), nil
			}
			return response(http.StatusBadGateway, nil), nil
		}}
		client, _ := ttlClient(t, server, Options{Retries: NoRetries})
		var reported []error
		client.OnError(func(err error) { reported = append(reported, err) })
		mustLoad(t, client)

		time.Sleep(61 * time.Second)
		if err := client.Load(context.Background()); err != nil {
			t.Errorf("Load returned the background failure: %v", err)
		}
		time.Sleep(30 * time.Second)
		mustLoad(t, client)
		if server.count() != 2 || len(reported) != 1 || client.Get("A") != "1" {
			t.Errorf("requests = %d, reported = %d, A = %q", server.count(), len(reported), client.Get("A"))
		}
		time.Sleep(31 * time.Second)
		mustLoad(t, client)
		if server.count() != 3 {
			t.Errorf("didn't check again a ttl after the failure: %d requests", server.count())
		}
	})
}

// --- stored copy ---

// seededStore holds a copy of state as the client with these options writes it.
func seededStore(t *testing.T, state storedState) *MemoryStore {
	t.Helper()
	keys := mustKeys(t, "https://acme.dopbase.dev", testToken)
	blob, err := keys.encodeState(state)
	if err != nil {
		t.Fatal(err)
	}
	store := NewMemoryStore()
	_ = store.Set(context.Background(), keys.id, blob)
	return store
}

func storedCopy(age time.Duration) storedState {
	return storedState{
		snapshot: runtimeSnapshot{
			ProjectID: "prj_1", Project: "shop", Environment: "production", EnvironmentID: "env_1",
			Revision: "r1", Entries: []secretEntry{{"A", "stored"}},
		},
		etag:      `"r1"`,
		fetchedAt: time.Now().Add(-age),
	}
}

func TestStoredCopySendsItsETagOnAColdStartAndIsUsedOnA304(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(_ int, req *http.Request) (*http.Response, error) { return notModified(req), nil }}
	client, _ := newTestClient(t, server, Options{Fallback: seededStore(t, storedCopy(time.Hour))})
	mustLoad(t, client)
	snapshot, _ := client.Snapshot()
	if server.request(1).Header.Get("If-None-Match") != `"r1"` || client.Get("A") != "stored" ||
		snapshot.Source != SourceLive || time.Since(snapshot.FetchedAt) > time.Minute {
		t.Errorf("A = %q, snapshot = %+v", client.Get("A"), snapshot)
	}
}

func TestStoredCopySkipsTheServerInsideTTL(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) { return ok("r2", "A", "live"), nil }}
	client, _ := ttlClient(t, server, Options{Fallback: seededStore(t, storedCopy(10*time.Second))})
	mustLoad(t, client)
	snapshot, _ := client.Snapshot()
	if server.count() != 0 || client.Get("A") != "stored" || snapshot.Source != SourceStore {
		t.Errorf("requests = %d, A = %q, source = %s", server.count(), client.Get("A"), snapshot.Source)
	}
}

func TestStoredCopyInsideTTLThatFailsValidateAsksTheServer(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) { return ok("r2", "A", "live"), nil }}
	client, _ := ttlClient(t, server, Options{
		Fallback: seededStore(t, storedCopy(10*time.Second)),
		Validate: func(v map[string]string) error {
			if v["A"] == "stored" {
				return errors.New("A changed shape")
			}
			return nil
		},
	})
	mustLoad(t, client)
	if server.count() != 1 || server.request(1).Header.Get("If-None-Match") != "" || client.Get("A") != "live" {
		t.Errorf("requests = %d, A = %q", server.count(), client.Get("A"))
	}
}

func TestStoredCopyIsUsedOnlyForTheEnvironmentEnvNames(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
		return response(http.StatusServiceUnavailable, nil), nil
	}}
	for env, used := range map[string]bool{"env_1": true, "shop/production": true, "env_other": false, "shop/staging": false} {
		client, _ := newTestClient(t, server, Options{Env: env, Retries: NoRetries, Fallback: seededStore(t, storedCopy(time.Hour))})
		err := client.Load(context.Background())
		if (err == nil) != used {
			t.Errorf("Env %s: err = %v, want the copy used = %v", env, err, used)
		}
	}
}

func TestStoredCopyIsUsedWhenTheServerIsDown(t *testing.T) {
	cleanEnv(t)
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
			return response(http.StatusServiceUnavailable, nil), nil
		}}
		client, logs := newTestClient(t, server, Options{Fallback: seededStore(t, storedCopy(time.Hour))})
		mustLoad(t, client)
		snapshot, _ := client.Snapshot()
		if client.Get("A") != "stored" || !snapshot.Stale || snapshot.Source != SourceStore || server.count() != 3 {
			t.Errorf("A = %q, snapshot = %+v, requests = %d", client.Get("A"), snapshot, server.count())
		}
		if !strings.Contains(logs.String(), "Using the stored copy from") {
			t.Errorf("no warning: %s", logs)
		}
	})
}

func TestStoredCopyIsNeverUsedOnAnAuthError(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
		return response(http.StatusUnauthorized, nil), nil
	}}
	client, _ := newTestClient(t, server, Options{Fallback: seededStore(t, storedCopy(time.Hour))})
	if err := client.Load(context.Background()); !errors.Is(err, ErrAuth) || client.Get("A") != "" {
		t.Errorf("err = %v, A = %q", err, client.Get("A"))
	}
}

func TestStoredCopyIsNotUsedWhenCloseCancelsTheFirstLoad(t *testing.T) {
	cleanEnv(t)
	started := make(chan struct{})
	server := &fakeServer{handle: func(_ int, req *http.Request) (*http.Response, error) {
		close(started)
		<-req.Context().Done()
		return nil, req.Context().Err()
	}}
	client, _ := newTestClient(t, server, Options{Fallback: seededStore(t, storedCopy(time.Hour))})
	go func() { <-started; _ = client.Close() }()
	err := client.Load(context.Background())
	if e := asError(t, err); e.Code != codeAborted || client.Get("A") != "" {
		t.Errorf("err = %v, A = %q", err, client.Get("A"))
	}
}

func TestStoredCopyOlderThanFallbackMaxAgeIsIgnored(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
		return response(http.StatusServiceUnavailable, nil), nil
	}}
	client, _ := newTestClient(t, server, Options{
		Retries: NoRetries, FallbackMaxAge: time.Hour, Fallback: seededStore(t, storedCopy(2*time.Hour)),
	})
	if err := client.Load(context.Background()); !errors.Is(err, ErrServer) {
		t.Errorf("err = %v", err)
	}
}

func TestLoadFailsWithNoServerAndNoCopy(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
		return response(http.StatusServiceUnavailable, nil), nil
	}}
	client, _ := newTestClient(t, server, Options{Retries: NoRetries, Fallback: NewMemoryStore()})
	if err := client.Load(context.Background()); !errors.Is(err, ErrServer) {
		t.Errorf("err = %v", err)
	}
	if _, loaded := client.Snapshot(); loaded {
		t.Error("Snapshot says loaded")
	}
}

func TestLoadWritesTheStoredCopy(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) { return ok("r1", "A", "1"), nil }}
	store := NewMemoryStore()
	client, _ := newTestClient(t, server, Options{Fallback: store})
	mustLoad(t, client)
	keys := mustKeys(t, "https://acme.dopbase.dev", testToken)
	blob, _ := store.Get(context.Background(), keys.id)
	state, ok := keys.decodeState(blob)
	if !ok || state.snapshot.Revision != "r1" || state.etag != `"r1"` {
		t.Errorf("stored %+v, %v", state, ok)
	}
}

// --- redaction and safety ---

func TestNeverPrintsTheTokenOrValues(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
		return ok("r1", "PASSWORD", "hunter2-value"), nil
	}}
	opts := Options{Token: testToken, Server: "acme.dopbase.dev"}
	client, _ := newTestClient(t, server, opts)
	mustLoad(t, client)

	var logged strings.Builder
	slog.New(slog.NewTextHandler(&logged, nil)).Info("x", "client", client, "options", opts)
	asJSON, _ := json.Marshal(client)
	printed := []string{
		fmt.Sprintf("%v %+v %#v %s %q", client, client, client, client, client),
		fmt.Sprintf("%v %+v %#v %s", opts, opts, opts, opts),
		string(asJSON), logged.String(),
	}
	for _, out := range printed {
		if strings.Contains(out, testToken) || strings.Contains(out, "hunter2-value") {
			t.Errorf("leaked: %s", out)
		}
	}
	if !strings.Contains(printed[0], RedactedToken) || !strings.Contains(printed[1], RedactedToken) {
		t.Errorf("the token isn't shown as %s: %s", RedactedToken, printed[0])
	}
}

func TestBackgroundErrorsWithNoListenerAreLogged(t *testing.T) {
	cleanEnv(t)
	synctest.Test(t, func(t *testing.T) {
		server := &fakeServer{handle: func(n int, _ *http.Request) (*http.Response, error) {
			if n == 1 {
				return ok("r1"), nil
			}
			return response(http.StatusServiceUnavailable, nil), nil
		}}
		client, logs := pollClient(t, server, Options{Interval: time.Minute, Retries: NoRetries})
		mustLoad(t, client)
		time.Sleep(70 * time.Second)
		synctest.Wait()
		if !strings.Contains(logs.String(), "Dopbase at https://acme.dopbase.dev returned 503.") {
			t.Errorf("log = %s", logs)
		}
	})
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
