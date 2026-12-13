package history

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

const retainedLogs = 20

type Logs struct {
	Stdout, Stderr *os.File
	dir, final     string
}

func logPath(id int64) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".nova", "logs", strconv.FormatInt(id, 10)), nil
}

func CreateLogs(id int64) (*Logs, error) {
	final, err := logPath(id)
	if err != nil {
		return nil, err
	}
	parent := filepath.Dir(final)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, fmt.Errorf("create log directory: %w", err)
	}
	dir, err := os.MkdirTemp(parent, ".active-")
	if err != nil {
		return nil, fmt.Errorf("create build logs: %w", err)
	}
	open := func(name string) (*os.File, error) {
		return os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	}
	logs := &Logs{dir: dir, final: final}
	logs.Stdout, err = open("stdout")
	if err == nil {
		logs.Stderr, err = open("stderr")
	}
	if err != nil {
		if logs.Stdout != nil {
			_ = logs.Stdout.Close()
		}
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("create build logs: %w", err)
	}
	return logs, nil
}

// Only completed builds have numeric directory names, so pruning cannot
// remove another command's live streams.
func (l *Logs) Close() error {
	if err := errors.Join(l.Stdout.Close(), l.Stderr.Close()); err != nil {
		return err
	}
	// A long-running build may finish after many higher-numbered builds.
	now := time.Now()
	if err := os.Chtimes(l.dir, now, now); err != nil {
		return err
	}
	if err := os.Rename(l.dir, l.final); err != nil {
		return err
	}
	parent := filepath.Dir(l.final)
	entries, err := os.ReadDir(parent)
	if err != nil {
		return err
	}
	var completed []os.FileInfo
	for _, entry := range entries {
		id, err := strconv.ParseInt(entry.Name(), 10, 64)
		if err == nil && id > 0 && entry.IsDir() {
			info, err := entry.Info()
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			completed = append(completed, info)
		}
	}
	slices.SortFunc(completed, func(a, b os.FileInfo) int {
		return a.ModTime().Compare(b.ModTime())
	})
	for _, old := range completed[:max(0, len(completed)-retainedLogs)] {
		if err := os.RemoveAll(filepath.Join(parent, old.Name())); err != nil {
			return err
		}
	}
	return nil
}

func Replay(id int64, stdout, stderr io.Writer) error {
	dir, err := logPath(id)
	if err != nil {
		return err
	}
	for _, stream := range []struct {
		name string
		dst  io.Writer
	}{{"stdout", stdout}, {"stderr", stderr}} {
		f, err := os.Open(filepath.Join(dir, stream.name))
		if os.IsNotExist(err) {
			return fmt.Errorf("no logs for build %d; only the latest %d compact builds retain logs", id, retainedLogs)
		}
		if err != nil {
			return err
		}
		_, err = io.Copy(stream.dst, f)
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("replay %s: %w", stream.name, err)
		}
	}
	return nil
}
