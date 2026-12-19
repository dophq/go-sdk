package dopbase

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestValidateSnapshotKeepsOnlyTheKnownFields(t *testing.T) {
	raw := json.RawMessage(`{"projectId":"prj_1","project":"shop","environment":"production",
		"environmentId":"env_1","revision":"r1","extra":"x",
		"entries":[{"key":"A","value":"1","comment":"dropped"},{"key":"B","value":""}]}`)
	s, err := validateSnapshot(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	want := runtimeSnapshot{
		ProjectID: "prj_1", Project: "shop", Environment: "production", EnvironmentID: "env_1", Revision: "r1",
		Entries: []secretEntry{{"A", "1"}, {"B", ""}},
	}
	if fmt.Sprint(s) != fmt.Sprint(want) {
		t.Errorf("got %+v", s)
	}
}

func TestValidateSnapshotRefusesWhatDopbaseRunRefuses(t *testing.T) {
	head := `"projectId":"prj_1","project":"shop","environment":"production","environmentId":"env_1","revision":"r1"`
	many := make([]string, maxEntries+1)
	for i := range many {
		many[i] = fmt.Sprintf(`{"key":"K%d","value":"v"}`, i)
	}
	cases := map[string]string{
		`null`: "data is missing.",
		`{"projectId":"","project":"shop","environment":"production","environmentId":"env_1","revision":"r1","entries":[]}`:   "projectId is empty.",
		`{"projectId":null,"project":"shop","environment":"production","environmentId":"env_1","revision":"r1","entries":[]}`: "projectId is empty.",
		`{` + head + `}`:                "entries is not a list.",
		`{` + head + `,"entries":null}`: "entries is not a list.",
		`{` + head + `,"entries":[` + strings.Join(many, ",") + `]}`:                 "more than 1000 entries.",
		`{` + head + `,"entries":[null]}`:                                            "an entry is malformed.",
		`{` + head + `,"entries":[{"key":"A","value":null}]}`:                        "an entry is malformed.",
		`{` + head + `,"entries":[{"Key":"A","Value":"1"}]}`:                         "an entry is malformed.",
		`{` + head + `,"entries":[{"key":"A","value":7}]}`:                           "an entry is malformed.",
		`{` + head + `,"entries":[{"key":"","value":"1"}]}`:                          "an entry has an empty key.",
		`{` + head + `,"entries":[{"key":"A=B","value":"1"}]}`:                       `key "A=B" contains '=' or NUL.`,
		`{` + head + `,"entries":[{"key":"A","value":"x\u0000"}]}`:                   "the value of A contains NUL.",
		`{` + head + `,"entries":[{"key":"A","value":"1"},{"key":"A","value":"2"}]}`: "key A appears twice.",
	}
	for raw, message := range cases {
		_, err := validateSnapshot(json.RawMessage(raw), "req-1")
		e, ok := err.(*Error)
		if !ok || e.Error() != "The runtime response was invalid: "+message || e.Code != codeResponse ||
			e.RequestID != "req-1" || !errors.Is(err, ErrValidation) {
			t.Errorf("%.80s: got %v", raw, err)
		}
	}
}

func TestValidateSnapshotNamesTheKeyButNeverTheValue(t *testing.T) {
	raw := `{"projectId":"prj_1","project":"shop","environment":"production","environmentId":"env_1","revision":"r1",
		"entries":[{"key":"PASSWORD","value":"hunter2\u0000"}]}`
	_, err := validateSnapshot(json.RawMessage(raw), "")
	e := asError(t, err)
	if len(e.Issues) != 1 || e.Issues[0] != (Issue{Key: "PASSWORD", Message: "value contains NUL"}) {
		t.Errorf("issues = %+v", e.Issues)
	}
	if strings.Contains(fmt.Sprintf("%v %+v", e, e.Issues), "hunter2") {
		t.Errorf("the value leaked: %v", e)
	}
}

func TestToValuesLetsServerValuesWinOverDefaults(t *testing.T) {
	got := toValues([]secretEntry{{"A", "server"}}, map[string]string{"A": "default", "B": "default"})
	if !reflect.DeepEqual(got, map[string]string{"A": "server", "B": "default"}) {
		t.Errorf("got %v", got)
	}
}
