package dopbase

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// runtimeSnapshot is the data of a RUNTIME_SECRETS_FETCHED response.
type runtimeSnapshot struct {
	ProjectID     string        `json:"projectId"`
	Project       string        `json:"project"`
	Environment   string        `json:"environment"`
	EnvironmentID string        `json:"environmentId"`
	Revision      string        `json:"revision"`
	Entries       []secretEntry `json:"entries"`
}

type secretEntry struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// maxEntries is the server's own limit; the CLI checks the same.
const maxEntries = 1000

// parseEnvelope reads {"success": true, "data": {...}}. encoding/json matches
// field names without regard to case and turns null into "", so the body is
// read through raw messages to check it as strictly as `dopbase run` does.
func parseEnvelope(body []byte, baseURL, requestID string) (runtimeSnapshot, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		// Usually a web page: a base path in DOPBASE_SERVER that the server's console answers.
		return runtimeSnapshot{}, responseInvalid(
			"the body is not JSON. Check that DOPBASE_SERVER ("+baseURL+") points at the Dopbase server.", requestID, nil)
	}
	if !bytes.Equal(bytes.TrimSpace(envelope["success"]), []byte("true")) {
		return runtimeSnapshot{}, responseInvalid("success is not true.", requestID, nil)
	}
	return validateSnapshot(envelope["data"], requestID)
}

// validateSnapshot makes the checks `dopbase run` makes before it trusts a
// response.
func validateSnapshot(raw json.RawMessage, requestID string) (runtimeSnapshot, error) {
	fail := func(message string, issues ...Issue) (runtimeSnapshot, error) {
		return runtimeSnapshot{}, responseInvalid(message, requestID, issues)
	}
	var record map[string]json.RawMessage
	if json.Unmarshal(raw, &record) != nil || record == nil {
		return fail("data is missing.")
	}
	var s runtimeSnapshot
	for _, field := range []struct {
		name string
		dst  *string
	}{
		{"projectId", &s.ProjectID},
		{"project", &s.Project},
		{"environment", &s.Environment},
		{"environmentId", &s.EnvironmentID},
		{"revision", &s.Revision},
	} {
		value, ok := jsonString(record[field.name])
		if !ok || value == "" {
			return fail(field.name + " is empty.")
		}
		*field.dst = value
	}

	var entries []json.RawMessage
	if !bytes.HasPrefix(bytes.TrimSpace(record["entries"]), []byte("[")) ||
		json.Unmarshal(record["entries"], &entries) != nil {
		return fail("entries is not a list.")
	}
	if len(entries) > maxEntries {
		return fail("more than " + strconv.Itoa(maxEntries) + " entries.")
	}
	seen := make(map[string]bool, len(entries))
	s.Entries = make([]secretEntry, 0, len(entries))
	for _, rawEntry := range entries {
		var entry map[string]json.RawMessage
		if json.Unmarshal(rawEntry, &entry) != nil {
			return fail("an entry is malformed.")
		}
		key, keyOK := jsonString(entry["key"])
		value, valueOK := jsonString(entry["value"])
		if !keyOK || !valueOK {
			return fail("an entry is malformed.")
		}
		if key == "" {
			return fail("an entry has an empty key.")
		}
		if strings.ContainsAny(key, "=\x00") {
			return fail("key "+strconv.Quote(key)+" contains '=' or NUL.", Issue{Key: key, Message: "contains '=' or NUL"})
		}
		if strings.Contains(value, "\x00") {
			return fail("the value of "+key+" contains NUL.", Issue{Key: key, Message: "value contains NUL"})
		}
		if seen[key] {
			return fail("key "+key+" appears twice.", Issue{Key: key, Message: "duplicate key"})
		}
		seen[key] = true
		s.Entries = append(s.Entries, secretEntry{Key: key, Value: value})
	}
	return s, nil
}

// jsonString decodes raw only when it is a JSON string, so null, numbers and
// missing fields don't pass as "".
func jsonString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var s string
	if json.Unmarshal(trimmed, &s) != nil {
		return "", false
	}
	return s, true
}

func responseInvalid(message, requestID string, issues []Issue) *Error {
	if len(issues) == 0 {
		issues = []Issue{{Message: message}}
	}
	return &Error{
		kind:      ErrValidation,
		Code:      codeResponse,
		RequestID: requestID,
		Issues:    issues,
		msg:       "The runtime response was invalid: " + message,
	}
}

func sortedKeys(m map[string]string) []string {
	return slices.Sorted(maps.Keys(m))
}

// toValues merges the entries over the defaults: server values win.
func toValues(entries []secretEntry, defaults map[string]string) map[string]string {
	values := make(map[string]string, len(entries)+len(defaults))
	for k, v := range defaults {
		values[k] = v
	}
	for _, e := range entries {
		values[e.Key] = e.Value
	}
	return values
}
