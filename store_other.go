//go:build !unix

package dopbase

import (
	"errors"
	"os"
)

// checkDir: without Unix owners, only check that the path is a folder.
func checkDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("dopbase: " + dir + " must be a folder")
	}
	return nil
}
