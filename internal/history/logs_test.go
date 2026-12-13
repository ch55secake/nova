package history

import (
	"io"
	"os"
	"testing"
	"time"
)

func TestLogRetention(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	active, err := CreateLogs(1)
	if err != nil {
		t.Fatal(err)
	}
	for id := int64(2); id <= retainedLogs+1; id++ {
		logs, err := CreateLogs(id)
		if err != nil {
			t.Fatal(err)
		}
		if err := logs.Close(); err != nil {
			t.Fatal(err)
		}
		if id == 2 {
			old := time.Now().Add(-time.Hour)
			if err := os.Chtimes(logs.final, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := active.Close(); err != nil {
		t.Fatal(err)
	}
	if err := Replay(1, io.Discard, io.Discard); err != nil {
		t.Fatalf("lost overlapping build: %v", err)
	}
	if err := Replay(2, io.Discard, io.Discard); err == nil {
		t.Fatal("oldest completed logs retained")
	}
	for _, path := range []string{active.final, active.final + "/stdout", active.final + "/stderr"} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("expected private logs: %s, %v", path, err)
		}
	}
}
