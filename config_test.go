package dopbase

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestNormalizeServer(t *testing.T) {
	cleanEnv(t)
	valid := map[string]string{
		"acme.dopbase.dev":                  "https://acme.dopbase.dev",
		"  acme.dopbase.dev/  ":             "https://acme.dopbase.dev",
		"https://example.com/dopbase/":      "https://example.com/dopbase",
		"HTTPS://Acme.Dopbase.DEV:443/Base": "https://acme.dopbase.dev/Base",
		"https://acme.dopbase.dev:8443":     "https://acme.dopbase.dev:8443",
		"http://localhost:8080":             "http://localhost:8080",
		"http://127.0.0.1:80":               "http://127.0.0.1",
		"http://[::1]:9000/":                "http://[::1]:9000",
	}
	for raw, want := range valid {
		got, err := normalizeServer(raw)
		if err != nil || got != want {
			t.Errorf("normalizeServer(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}

	invalid := map[string]string{
		"":                                 codeHostMissing,
		"http://acme.dopbase.dev":          codeHostInsecure,
		"https://user:pw@acme.dopbase.dev": codeHostInvalid,
		"https://acme.dopbase.dev/?a=1":    codeHostInvalid,
		"https://acme.dopbase.dev/#top":    codeHostInvalid,
		"dop://acme.dopbase.dev":           codeHostInvalid,
		"ftp://acme.dopbase.dev":           codeHostInvalid,
		"https://bücher.example":           codeHostInvalid,
		"https://acme.dopbase.dev:port":    codeHostInvalid,
	}
	for raw, code := range invalid {
		_, err := normalizeServer(raw)
		if e, ok := err.(*Error); !ok || e.Code != code || !errors.Is(err, ErrConfig) {
			t.Errorf("normalizeServer(%q) error = %v; want code %s", raw, err, code)
		}
	}
}

func TestResolveConfigReadsTheEnvironment(t *testing.T) {
	cleanEnv(t)
	t.Setenv("DOPBASE_SERVER", "acme.dopbase.dev")
	t.Setenv("DOPBASE_TOKEN", testToken)
	t.Setenv("DOPBASE_ENV", "shop/prod eu")

	cfg, err := resolveConfig(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.token != testToken {
		t.Errorf("token = %q", cfg.token)
	}
	want := "https://acme.dopbase.dev/api/v1/runtime/secrets?reference=shop%2Fprod%20eu"
	if cfg.endpoint != want {
		t.Errorf("endpoint = %q, want %q", cfg.endpoint, want)
	}
}

func TestResolveConfigLetsOptionsWin(t *testing.T) {
	cleanEnv(t)
	t.Setenv("DOPBASE_SERVER", "env.dopbase.dev")
	t.Setenv("DOPBASE_TOKEN", "dbs_"+strings.Repeat("e", 43))
	t.Setenv("DOPBASE_ENV", "env_from_env")

	cfg, err := resolveConfig(Options{Server: "opt.dopbase.dev", Token: testToken, Env: "env_from_options"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.baseURL != "https://opt.dopbase.dev" || cfg.token != testToken || cfg.reference != "env_from_options" {
		t.Errorf("got %q %q %q", cfg.baseURL, cfg.token, cfg.reference)
	}
}

func TestResolveConfigIgnoresOldServerNamesAndSaysSo(t *testing.T) {
	cleanEnv(t)
	t.Setenv("DOPBASE_TOKEN", testToken)
	t.Setenv("DOPBASE_HOST", "0.0.0.0")

	_, err := resolveConfig(Options{})
	if !strings.HasSuffix(err.Error(), "\nDOPBASE_HOST is set, but the SDK reads the server only from DOPBASE_SERVER.") {
		t.Errorf("message = %q", err.Error())
	}

	t.Setenv("DOPBASE_URL", "https://old.dopbase.dev")
	_, err = resolveConfig(Options{})
	if !strings.HasSuffix(err.Error(), "\nDOPBASE_HOST and DOPBASE_URL are set, but the SDK reads the server only from DOPBASE_SERVER.") {
		t.Errorf("message = %q", err.Error())
	}
}

func TestResolveConfigAppliesTheDefaults(t *testing.T) {
	cleanEnv(t)
	cfg, err := resolveConfig(Options{Server: "acme.dopbase.dev", Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	got := []any{cfg.refresh, cfg.interval, cfg.ttl, cfg.timeout, cfg.retries, cfg.fallbackMaxAge}
	want := []any{RefreshPoll, 5 * time.Minute, 60 * time.Second, 5 * time.Second, 2, 7 * 24 * time.Hour}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("default %d = %v, want %v", i, got[i], want[i])
		}
	}
}

func TestResolveConfigPicksTTLOnServerless(t *testing.T) {
	cleanEnv(t)
	t.Setenv("AWS_LAMBDA_FUNCTION_NAME", "checkout")
	cfg, err := resolveConfig(Options{Server: "acme.dopbase.dev", Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.refresh != RefreshTTL || cfg.longRunning {
		t.Errorf("refresh = %q, longRunning = %v", cfg.refresh, cfg.longRunning)
	}
}

func TestResolveConfigTurnsRetriesOff(t *testing.T) {
	cleanEnv(t)
	cfg, err := resolveConfig(Options{Server: "acme.dopbase.dev", Token: testToken, Retries: NoRetries})
	if err != nil || cfg.retries != 0 {
		t.Errorf("retries = %d, %v", cfg.retries, err)
	}
}

func TestResolveConfigNamesABadTokenWithoutPrintingIt(t *testing.T) {
	cleanEnv(t)
	_, err := resolveConfig(Options{Server: "acme.dopbase.dev"})
	if e := asError(t, err); e.Code != codeTokenMissing {
		t.Errorf("code = %s", e.Code)
	}
	bad := "dbs_short-and-secret"
	_, err = resolveConfig(Options{Server: "acme.dopbase.dev", Token: bad})
	if e := asError(t, err); e.Code != codeTokenInvalid || strings.Contains(e.Error(), "short-and-secret") {
		t.Errorf("code = %s, message = %q", e.Code, e.Error())
	}
}

func TestResolveConfigRefusesBadOptions(t *testing.T) {
	cleanEnv(t)
	base := Options{Server: "acme.dopbase.dev", Token: testToken}
	cases := map[string]func(*Options){
		"Interval must be at least 15s": func(o *Options) { o.Interval = 14 * time.Second },
		"Retries must be from 0 to 5":   func(o *Options) { o.Retries = 6 },
		"TTL can't be negative":         func(o *Options) { o.TTL = -time.Second },
		"aren't available yet":          func(o *Options) { o.Refresh = "stream" },
		"Refresh must be RefreshAuto":   func(o *Options) { o.Refresh = "sometimes" },
	}
	for want, change := range cases {
		o := base
		change(&o)
		_, err := resolveConfig(o)
		if err == nil || !strings.Contains(err.Error(), want) || !errors.Is(err, ErrConfig) {
			t.Errorf("%s: got %v", want, err)
		}
	}
}
