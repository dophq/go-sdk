package dopbase

import (
	"context"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
)

type mapEnv map[string]string

func (m mapEnv) Lookup(key string) (string, bool) { v, ok := m[key]; return v, ok }
func (m mapEnv) Set(key, value string) error      { m[key] = value; return nil }
func (m mapEnv) Unset(key string) error           { delete(m, key); return nil }

func TestInjectSkipsReservedAndCodeLoadingNamesUnlessAllowed(t *testing.T) {
	env := mapEnv{}
	values := map[string]string{
		"API_KEY": "1", "PATH": "/evil", "DOPBASE_TOKEN": "x", "XDG_CONFIG_HOME": "x", "LC_ALL": "x",
		"LD_PRELOAD": "evil.so", "NODE_OPTIONS": "--require evil",
	}
	result, err := inject(env, values, InjectOptions{Allow: []string{"NODE_OPTIONS"}}, map[string]bool{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(env, mapEnv{"API_KEY": "1", "NODE_OPTIONS": "--require evil"}) {
		t.Errorf("env = %v", env)
	}
	if !reflect.DeepEqual(result.blocked, []string{"LD_PRELOAD"}) {
		t.Errorf("blocked = %v", result.blocked)
	}
}

func TestInjectLeavesExistingVariablesAloneUnlessOverride(t *testing.T) {
	env := mapEnv{"PORT": "8080", "EMPTY": ""}
	values := map[string]string{"PORT": "9090", "EMPTY": "filled"}
	_, _ = inject(env, values, InjectOptions{}, map[string]bool{})
	if env["PORT"] != "8080" || env["EMPTY"] != "" {
		t.Errorf("without Override: %v", env)
	}
	_, _ = inject(env, values, InjectOptions{Override: true}, map[string]bool{})
	if env["PORT"] != "9090" || env["EMPTY"] != "filled" {
		t.Errorf("with Override: %v", env)
	}
}

func TestInjectFiltersWithOnlyExcludeAndPrefix(t *testing.T) {
	values := map[string]string{"APP_A": "1", "APP_B": "2", "OTHER": "3"}
	cases := []struct {
		opts InjectOptions
		want mapEnv
	}{
		{InjectOptions{Only: []string{"APP_A", "OTHER"}}, mapEnv{"APP_A": "1", "OTHER": "3"}},
		{InjectOptions{Only: []string{}}, mapEnv{}},
		{InjectOptions{Exclude: []string{"APP_B"}}, mapEnv{"APP_A": "1", "OTHER": "3"}},
		{InjectOptions{Prefix: "APP_"}, mapEnv{"APP_A": "1", "APP_B": "2"}},
	}
	for _, tc := range cases {
		env := mapEnv{}
		_, _ = inject(env, values, tc.opts, map[string]bool{})
		if !reflect.DeepEqual(env, tc.want) {
			t.Errorf("%+v: env = %v", tc.opts, env)
		}
	}
}

func TestInjectUpdatesAndRemovesOnlyTheKeysItSet(t *testing.T) {
	env := mapEnv{"MINE_LATER": "theirs"}
	owned := map[string]bool{}
	_, _ = inject(env, map[string]string{"A": "1", "B": "2", "MINE_LATER": "x"}, InjectOptions{}, owned)
	_, _ = inject(env, map[string]string{"A": "changed"}, InjectOptions{}, owned)
	if !reflect.DeepEqual(env, mapEnv{"A": "changed", "MINE_LATER": "theirs"}) {
		t.Errorf("env = %v", env)
	}
}

func TestClientInjectFillsTheEnvironmentAndRemovesTheToken(t *testing.T) {
	cleanEnv(t)
	t.Setenv("DOPBASE_SERVER", "acme.dopbase.dev")
	t.Setenv("DOPBASE_TOKEN", testToken)
	t.Setenv("INJECTED_GREETING", "")
	_ = os.Unsetenv("INJECTED_GREETING")
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
		return ok("r1", "INJECTED_GREETING", "hello"), nil
	}}
	client, err := New(Options{Refresh: RefreshOnce, Fallback: NoFallback, HTTPClient: &http.Client{Transport: server}})
	if err != nil {
		t.Fatal(err)
	}
	mustLoad(t, client)
	if err := client.Inject(InjectOptions{}); err != nil {
		t.Fatal(err)
	}

	if got := os.Getenv("INJECTED_GREETING"); got != "hello" {
		t.Errorf("INJECTED_GREETING = %q", got)
	}
	if _, set := os.LookupEnv("DOPBASE_TOKEN"); set {
		t.Error("DOPBASE_TOKEN is still in the environment")
	}
	// A second client in the same process still finds the token.
	if _, err := New(Options{Fallback: NoFallback}); err != nil {
		t.Errorf("a second client couldn't start: %v", err)
	}
}

func TestClientInjectKeepsTheTokenAndSyncsLaterChangesWhenAsked(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(n int, req *http.Request) (*http.Response, error) {
		if n == 1 {
			return ok("r1", "SYNCED_FLAG", "off"), nil
		}
		return ok("r2", "SYNCED_FLAG", "on"), nil
	}}
	client, _ := newTestClient(t, server, Options{})
	client.env = mapEnv{"DOPBASE_TOKEN": testToken}
	mustLoad(t, client)
	if err := client.Inject(InjectOptions{KeepToken: true, Sync: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	env := client.env.(mapEnv)
	if env["SYNCED_FLAG"] != "on" || env["DOPBASE_TOKEN"] != testToken {
		t.Errorf("env = %v", env)
	}
}

func TestClientInjectWarnsAboutBlockedNames(t *testing.T) {
	cleanEnv(t)
	server := &fakeServer{handle: func(int, *http.Request) (*http.Response, error) {
		return ok("r1", "LD_PRELOAD", "evil.so"), nil
	}}
	client, logs := newTestClient(t, server, Options{})
	client.env = mapEnv{}
	mustLoad(t, client)
	_ = client.Inject(InjectOptions{})
	if !strings.Contains(logs.String(), "Not injecting LD_PRELOAD: these names load extra code.") {
		t.Errorf("log = %s", logs)
	}
}
