//go:build unix

package dopbase

import (
	"errors"
	"os"
	"syscall"
)

// checkDir: MkdirAll's mode doesn't apply to a folder that already exists, so
// check who owns it and that others can't write to it.
func checkDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(stat.Uid) != os.Getuid() || info.Mode().Perm()&0o002 != 0 {
		return errors.New("dopbase: " + dir + " must be a folder this user owns and others can't write to")
	}
	return nil
}
