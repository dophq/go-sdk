package dopbase

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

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

func TestDiffValuesByKey(t *testing.T) {
	got := diffValues(
		map[string]string{"KEEP": "1", "CHANGE": "old", "GONE": "x"},
		map[string]string{"KEEP": "1", "CHANGE": "new", "NEW": "y"},
	)
	want := ChangeSet{Added: []string{"NEW"}, Changed: []string{"CHANGE"}, Removed: []string{"GONE"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
}
