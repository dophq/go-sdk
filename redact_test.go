package dopbase

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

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
	if !strings.Contains(printed[0], redactedToken) || !strings.Contains(printed[1], redactedToken) {
		t.Errorf("the token isn't shown as %s: %s", redactedToken, printed[0])
	}
}
