package dopbase

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"time"
)

// The stored copy uses the Node SDK's format: the same key derivation, cipher
// and record, so a copy one SDK wrote is a copy the other can read.
var (
	cacheSalt = []byte("dopbase-sdk-cache-v1")
	cacheAAD  = []byte("dopbase-sdk-record-v1")
)

const (
	ivBytes       = 12
	recordVersion = 1
)

type cacheKeys struct {
	// id is the store key: a hash, so it reveals neither the token nor the server.
	id  string
	gcm cipher.AEAD
}

// deriveCacheKeys makes one AES-256-GCM key per (server, token), derived with
// HKDF from the token.
func deriveCacheKeys(baseURL, token string) (cacheKeys, error) {
	digest := sha256.Sum256([]byte("dopbase-sdk-cache-id\x00" + baseURL + "\x00" + token))
	key, err := hkdf.Key(sha256.New, []byte(token), cacheSalt, baseURL, 32)
	if err != nil {
		return cacheKeys{}, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return cacheKeys{}, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return cacheKeys{}, err
	}
	return cacheKeys{id: hex.EncodeToString(digest[:16]), gcm: gcm}, nil
}

// seal returns the IV followed by the ciphertext.
func (k cacheKeys) seal(plaintext []byte) []byte {
	blob := make([]byte, ivBytes, ivBytes+len(plaintext)+k.gcm.Overhead())
	_, _ = rand.Read(blob)
	return k.gcm.Seal(blob, blob, plaintext, cacheAAD)
}

// open fails if the blob was changed, or was sealed with another token or server.
func (k cacheKeys) open(blob []byte) ([]byte, error) {
	if len(blob) < ivBytes {
		return nil, errors.New("stored copy is too short")
	}
	return k.gcm.Open(nil, blob[:ivBytes], blob[ivBytes:], cacheAAD)
}

// storedState is what the client holds, and what a store keeps (encrypted).
type storedState struct {
	snapshot runtimeSnapshot
	// etag is empty when there is none.
	etag string
	// fetchedAt is when the server last confirmed these values.
	fetchedAt time.Time
}

// record is the JSON inside the encrypted copy. fetchedAt is in milliseconds
// since the epoch and etag is null when there is none, as the Node SDK writes them.
type record struct {
	V         int             `json:"v"`
	Snapshot  json.RawMessage `json:"snapshot"`
	Etag      *string         `json:"etag"`
	FetchedAt json.Number     `json:"fetchedAt"`
}

func (k cacheKeys) encodeState(state storedState) ([]byte, error) {
	snapshot, err := json.Marshal(state.snapshot)
	if err != nil {
		return nil, err
	}
	r := record{
		V:         recordVersion,
		Snapshot:  snapshot,
		FetchedAt: json.Number(formatMillis(state.fetchedAt)),
	}
	if state.etag != "" {
		r.Etag = &state.etag
	}
	plaintext, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	return k.seal(plaintext), nil
}

// decodeState returns false for anything that doesn't decrypt or doesn't look
// like a record.
func (k cacheKeys) decodeState(blob []byte) (storedState, bool) {
	plaintext, err := k.open(blob)
	if err != nil {
		return storedState{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(plaintext))
	dec.UseNumber()
	var r record
	if dec.Decode(&r) != nil || r.V != recordVersion {
		return storedState{}, false
	}
	millis, err := r.FetchedAt.Float64()
	if err != nil {
		return storedState{}, false
	}
	snapshot, err := validateSnapshot(r.Snapshot, "")
	if err != nil {
		return storedState{}, false
	}
	state := storedState{snapshot: snapshot, fetchedAt: time.UnixMilli(int64(millis))}
	if r.Etag != nil {
		state.etag = *r.Etag
	}
	return state, true
}

func formatMillis(t time.Time) string {
	return strconv.FormatInt(t.UnixMilli(), 10)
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

// ChangeSet names the keys a refresh added, changed or removed. It holds key
// names only, never values. Each list is sorted.
type ChangeSet struct {
	Added   []string
	Changed []string
	Removed []string
}

func (c ChangeSet) empty() bool {
	return len(c.Added)+len(c.Changed)+len(c.Removed) == 0
}

func (c ChangeSet) touches(keys map[string]bool) bool {
	for _, list := range [][]string{c.Added, c.Changed, c.Removed} {
		for _, key := range list {
			if keys[key] {
				return true
			}
		}
	}
	return false
}

func diffValues(before, after map[string]string) ChangeSet {
	var changes ChangeSet
	for _, key := range sortedKeys(after) {
		old, ok := before[key]
		switch {
		case !ok:
			changes.Added = append(changes.Added, key)
		case old != after[key]:
			changes.Changed = append(changes.Changed, key)
		}
	}
	for _, key := range sortedKeys(before) {
		if _, ok := after[key]; !ok {
			changes.Removed = append(changes.Removed, key)
		}
	}
	return changes
}
