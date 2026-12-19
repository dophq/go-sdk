package dopbase

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
)

// Store keeps the encrypted copy of the last good values. It's read on a
// cold start (in place of the server within TTL, otherwise for the stored
// ETag) and when the server can't be reached. Values arrive encrypted, so a
// store never sees plaintext.
type Store interface {
	// Get returns nil and no error when nothing is stored under key.
	Get(ctx context.Context, key string) ([]byte, error)
	Set(ctx context.Context, key string, value []byte) error
}

// NoFallback, as Options.Fallback, turns the stored copy off.
var NoFallback Store = disabledStore{}

type disabledStore struct{}

func (disabledStore) Get(context.Context, string) ([]byte, error) { return nil, nil }
func (disabledStore) Set(context.Context, string, []byte) error   { return nil }

// MemoryStore keeps entries in this process only. It's useful in tests, or to
// share a copy between clients.
type MemoryStore struct {
	mu      sync.Mutex
	entries map[string][]byte
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{entries: map[string][]byte{}}
}

// Get returns a copy of the bytes stored under key, or nil if there are none.
func (m *MemoryStore) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if value, ok := m.entries[key]; ok {
		return append([]byte(nil), value...), nil
	}
	return nil, nil
}

// Set stores a copy of value under key.
func (m *MemoryStore) Set(_ context.Context, key string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries[key] = append([]byte(nil), value...)
	return nil
}

// FileStore keeps one encrypted file per server and token, readable by the
// current user only.
type FileStore struct {
	dir string
}

// NewFileStore returns a FileStore in dir. The folder is created on the first
// write, readable by its owner only.
func NewFileStore(dir string) *FileStore {
	return &FileStore{dir: dir}
}

var hexKey = regexp.MustCompile(`^[0-9a-f]+$`)

// Get reads <key>.bin from the folder. It returns nil, nil when the file or
// the folder doesn't exist, and an error when the folder is unsafe.
func (s *FileStore) Get(_ context.Context, key string) ([]byte, error) {
	path, err := s.path(key)
	if err != nil {
		return nil, err
	}
	if err := checkDir(s.dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

// Set writes <key>.bin with mode 0600, creating the folder with mode 0700 if
// needed. It writes a temporary file and renames it, so a reader never sees
// half a copy.
func (s *FileStore) Set(_ context.Context, key string, value []byte) error {
	path, err := s.path(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	if err := checkDir(s.dir); err != nil {
		return err
	}
	// Write then rename, so a reader never sees half a file. CreateTemp
	// makes the file with mode 0600.
	temp, err := os.CreateTemp(s.dir, key+".*.tmp")
	if err != nil {
		return err
	}
	_, writeErr := temp.Write(value)
	closeErr := temp.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = os.Remove(temp.Name())
		return err
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		_ = os.Remove(temp.Name())
		return err
	}
	return nil
}

func (s *FileStore) path(key string) (string, error) {
	if !hexKey.MatchString(key) {
		return "", errors.New("dopbase: store keys must be hex")
	}
	return filepath.Join(s.dir, key+".bin"), nil
}

// defaultCacheDir is DOPBASE_CACHE_DIR if set. Otherwise the user's cache
// folder on a server, and a per-user folder in the temp dir on serverless,
// where the home directory is often read-only or missing.
func defaultCacheDir(longRunning bool) string {
	if dir := readEnv("DOPBASE_CACHE_DIR"); dir != "" {
		return dir
	}
	if longRunning {
		if dir, err := os.UserCacheDir(); err == nil {
			return filepath.Join(dir, "dopbase")
		}
	}
	// The temp dir is shared, so another user could create a fixed name first.
	return filepath.Join(os.TempDir(), "dopbase-"+currentUser())
}

var unsafeName = regexp.MustCompile(`[^\w.-]`)

func currentUser() string {
	if uid := os.Getuid(); uid >= 0 {
		return strconv.Itoa(uid)
	}
	if name := os.Getenv("USERNAME"); name != "" {
		return unsafeName.ReplaceAllString(name, "_")
	}
	return "user"
}
