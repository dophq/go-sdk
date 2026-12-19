package dopbase

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"
)

func testState() storedState {
	return storedState{
		snapshot: runtimeSnapshot{
			ProjectID: "prj_1", Project: "shop", Environment: "production", EnvironmentID: "env_1", Revision: "r1",
			Entries: []secretEntry{{"A", "1"}, {"B", "two"}},
		},
		etag:      `"r1"`,
		fetchedAt: time.UnixMilli(1_760_000_000_123),
	}
}

func mustKeys(t *testing.T, baseURL, token string) cacheKeys {
	t.Helper()
	keys, err := deriveCacheKeys(baseURL, token)
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func TestStoredStateRoundTrips(t *testing.T) {
	keys := mustKeys(t, "https://acme.dopbase.dev", testToken)
	blob, err := keys.encodeState(testState())
	if err != nil {
		t.Fatal(err)
	}
	got, ok := keys.decodeState(blob)
	if !ok || !reflect.DeepEqual(got, testState()) {
		t.Errorf("got %+v, %v", got, ok)
	}
}

func TestStoredStateCantBeReadWithAnotherTokenOrServerOrAfterTampering(t *testing.T) {
	keys := mustKeys(t, "https://acme.dopbase.dev", testToken)
	blob, err := keys.encodeState(testState())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := mustKeys(t, "https://acme.dopbase.dev", "dbs_"+testToken[5:]+"x").decodeState(blob); ok {
		t.Error("another token read the copy")
	}
	if _, ok := mustKeys(t, "https://other.dopbase.dev", testToken).decodeState(blob); ok {
		t.Error("another server read the copy")
	}
	blob[len(blob)-1] ^= 1
	if _, ok := keys.decodeState(blob); ok {
		t.Error("a changed copy was read")
	}
}

func TestStoredStateKeepsNoPlaintext(t *testing.T) {
	keys := mustKeys(t, "https://acme.dopbase.dev", testToken)
	blob, _ := keys.encodeState(testState())
	if len(blob) == 0 || bytes.Contains(blob, []byte("two")) || bytes.Contains(blob, []byte("production")) {
		t.Errorf("the copy holds plaintext")
	}
}

func TestStoreIDDiffersPerServerAndToken(t *testing.T) {
	a := mustKeys(t, "https://acme.dopbase.dev", testToken).id
	b := mustKeys(t, "https://other.dopbase.dev", testToken).id
	c := mustKeys(t, "https://acme.dopbase.dev", "dbs_"+testToken[5:]+"x").id
	if a == b || a == c || len(a) != 32 {
		t.Errorf("ids %s %s %s", a, b, c)
	}
}

// testdata/node-stored-copy.json was written by the Node SDK 0.1.2 with
// scratch script node-fixture.mjs: a mixed-case server with :443 and a base
// path, and a non-ASCII value.
func TestReadsACopyTheNodeSDKWrote(t *testing.T) {
	raw, err := os.ReadFile("testdata/node-stored-copy.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Server, Token, ID, Blob string
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	baseURL, err := normalizeServer(fixture.Server)
	if err != nil {
		t.Fatal(err)
	}
	keys := mustKeys(t, baseURL, fixture.Token)
	if keys.id != fixture.ID {
		t.Fatalf("store id = %s, the Node SDK used %s", keys.id, fixture.ID)
	}
	blob, _ := base64.StdEncoding.DecodeString(fixture.Blob)
	state, ok := keys.decodeState(blob)
	if !ok {
		t.Fatal("couldn't open the Node SDK's copy")
	}
	want := []secretEntry{{"DATABASE_URL", "postgres://fixture"}, {"GREETING", "héllo wörld"}}
	if !reflect.DeepEqual(state.snapshot.Entries, want) || state.etag != `"etag-fixture"` || state.snapshot.Revision != "rev-fixture-1" {
		t.Errorf("got %+v", state)
	}
}

func TestToValuesLetsServerValuesWinOverDefaults(t *testing.T) {
	got := toValues([]secretEntry{{"A", "server"}}, map[string]string{"A": "default", "B": "default"})
	if !reflect.DeepEqual(got, map[string]string{"A": "server", "B": "default"}) {
		t.Errorf("got %v", got)
	}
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
