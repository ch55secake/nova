// Package atomicfile publishes files by renaming a sibling temporary file.
package atomicfile

import (
	"os"
	"path/filepath"
)

// Write replaces path only after a successful close. A nil mode keeps the
// private permissions assigned by CreateTemp, including the caller's umask.
func Write(path, pattern string, data []byte, mode *os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), pattern)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if mode != nil {
		err = f.Chmod(*mode)
	}
	if err == nil {
		_, err = f.Write(data)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
