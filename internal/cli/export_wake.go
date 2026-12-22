package cli

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// The FIFO carries only a wake-up, never build data. A stale FIFO has no
// reader, so a nonblocking writer falls back to starting a fresh uploader.
func exportPipe(repo string, reader bool) (int, *os.File, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return -1, nil, err
	}
	path := filepath.Join(home, ".nova", "export-"+repo+".fifo")
	mode := unix.O_WRONLY
	if reader {
		if err := unix.Mkfifo(path, 0600); err != nil && err != unix.EEXIST {
			return -1, nil, err
		}
		// Keep the write end open too so an idle read waits instead of seeing EOF.
		mode = unix.O_RDWR
	}
	fd, err := unix.Open(path, mode|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return -1, nil, err
	}
	var stat unix.Stat_t
	if unix.Fstat(fd, &stat) != nil || stat.Mode&unix.S_IFMT != unix.S_IFIFO {
		_ = unix.Close(fd)
		return -1, nil, unix.EINVAL
	}
	// Use a regular file for the handoff lock: flock on a FIFO isn't portable.
	gate, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
	if err != nil {
		_ = unix.Close(fd)
		return -1, nil, err
	}
	return fd, gate, nil
}

func wakeExport(repo string) bool {
	fd, gate, err := exportPipe(repo, false)
	if err != nil {
		return false
	}
	defer func() { _ = gate.Close() }()
	defer func() { _ = unix.Close(fd) }()
	// Serialize with the worker's final read. Never wait on an exiting worker.
	if unix.Flock(int(gate.Fd()), unix.LOCK_SH|unix.LOCK_NB) != nil {
		return false
	}
	n, err := unix.Write(fd, []byte{1})
	return err == nil && n == 1
}

// Drain immediately, then briefly reuse the process across nearby builds.
// No delivery lock or transaction is held while waiting. Retry a failure
// only after another committed build wakes us.
func drainExports(ctx context.Context, repo string, drain func() error) error {
	const idle = 2 * time.Second
	until := time.Now().Add(45 * time.Second)
	for {
		err := drain()
		deadline := time.Now().Add(idle)
		if ctx.Err() != nil || deadline.After(until) || !waitForExport(ctx, repo, deadline) {
			return err
		}
	}
}

// Listen only while idle. Coalesce simultaneous writes into a single drain;
// a notification during an upload must not immediately retry a failed batch.
func waitForExport(ctx context.Context, repo string, deadline time.Time) bool {
	fd, gate, err := exportPipe(repo, true)
	if err != nil {
		return false
	}
	defer func() { _ = gate.Close() }()
	pipe := os.NewFile(uintptr(fd), "export wake")
	defer func() { _ = pipe.Close() }()
	if pipe.SetReadDeadline(deadline) != nil {
		return false
	}
	stop := context.AfterFunc(ctx, func() { _ = pipe.SetReadDeadline(time.Now()) })
	defer stop()
	var signals [4096]byte
	if n, _ := pipe.Read(signals[:]); n > 0 || ctx.Err() != nil {
		return n > 0 && ctx.Err() == nil
	}
	// A writer racing the timeout either wakes us here or sees the lock
	// (or no reader) and starts a new worker. Close before releasing the gate.
	if unix.Flock(int(gate.Fd()), unix.LOCK_EX) != nil {
		return false
	}
	n, _ := unix.Read(fd, signals[:])
	return n > 0
}
