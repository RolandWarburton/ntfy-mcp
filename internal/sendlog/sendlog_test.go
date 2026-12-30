package sendlog

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDailyFilesAndRetention(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"notifications-2026-12-01.jsonl", "notifications-2026-12-02.jsonl", "notifications-old.jsonl", "keep.txt"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	loc := time.FixedZone("", 11*3600)
	// 31 December in loc, still the 30th in UTC.
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, loc).UTC()
	l := &Log{dir: dir, days: 30, loc: loc, log: slog.Default(), now: func() time.Time { return now }}
	l.prune()
	exists := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
	if exists("notifications-2026-12-01.jsonl") {
		t.Error("the 31st day back is still there")
	}
	for _, f := range []string{"notifications-2026-12-02.jsonl", "notifications-old.jsonl", "keep.txt"} {
		if !exists(f) {
			t.Errorf("%s was deleted", f)
		}
	}

	l.Write(Entry{Who: "you@example.com", Action: "send", Result: "ok"})
	b, err := os.ReadFile(filepath.Join(dir, "notifications-2026-12-31.jsonl"))
	if err != nil || !strings.Contains(string(b), `"time":"2026-12-31T09:00:00+11:00"`) {
		t.Errorf("%s, %v", b, err)
	}
}

func TestOpenRefusesUnwritableFolder(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	os.WriteFile(file, nil, 0o600)
	if _, err := Open(file, 30, time.UTC, slog.Default()); err == nil {
		t.Error("opened a file as the log folder")
	}
}
