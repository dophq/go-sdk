package dopbase

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestFileStoreWritesFilesOnlyTheOwnerCanReadAndReadsThemBack(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache")
	store := NewFileStore(dir)
	ctx := context.Background()

	if got, err := store.Get(ctx, "abc123"); got != nil || err != nil {
		t.Fatalf("before any write: %q, %v", got, err)
	}
	if err := store.Set(ctx, "abc123", []byte("sealed")); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, "abc123")
	if err != nil || string(got) != "sealed" {
		t.Fatalf("read back %q, %v", got, err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	file, _ := os.Stat(filepath.Join(dir, "abc123.bin"))
	folder, _ := os.Stat(dir)
	if file.Mode().Perm() != 0o600 || folder.Mode().Perm() != 0o700 {
		t.Errorf("modes: file %o, folder %o", file.Mode().Perm(), folder.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("left %d files, want only the copy", len(entries))
	}
}

func TestFileStoreRefusesKeysThatCouldEscapeTheFolder(t *testing.T) {
	store := NewFileStore(t.TempDir())
	for _, key := range []string{"../evil", "ABC", "a/b", ""} {
		if err := store.Set(context.Background(), key, []byte("x")); err == nil {
			t.Errorf("Set(%q) was allowed", key)
		}
	}
}

func TestFileStoreRefusesAFolderOthersCanWriteTo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permissions")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := NewFileStore(dir).Set(context.Background(), "abc", []byte("x")); err == nil {
		t.Error("wrote into a folder anyone can write to")
	}
}

func TestDefaultCacheDir(t *testing.T) {
	cleanEnv(t)
	userCache, err := os.UserCacheDir()
	if err != nil {
		t.Skip("no user cache folder here")
	}
	if got := defaultCacheDir(true); got != filepath.Join(userCache, "dopbase") {
		t.Errorf("server: %s", got)
	}
	if got := defaultCacheDir(false); got != filepath.Join(os.TempDir(), "dopbase-"+currentUser()) {
		t.Errorf("serverless: %s", got)
	}
	t.Setenv("DOPBASE_CACHE_DIR", "/srv/cache")
	if got := defaultCacheDir(false); got != "/srv/cache" {
		t.Errorf("DOPBASE_CACHE_DIR: %s", got)
	}
}
