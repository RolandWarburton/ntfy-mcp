// Package sendlog records sends and cancels in one file per day and deletes
// old files. It never records a title, message, link or token.
package sendlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Entry is one line of the log.
type Entry struct {
	Time      string `json:"time"`
	Who       string `json:"who"`
	Action    string `json:"action"` // send or cancel
	Topic     string `json:"topic,omitempty"`
	Priority  int    `json:"priority,omitempty"`
	ID        string `json:"id,omitempty"`
	Scheduled string `json:"scheduled,omitempty"` // when it is due, if scheduled
	Result    string `json:"result"`              // ok, or an error code
}

const (
	prefix = "notifications-"
	suffix = ".jsonl"
)

type Log struct {
	dir  string
	days int
	loc  *time.Location
	log  *slog.Logger // for the log's own failures
	now  func() time.Time
	mu   sync.Mutex
}

// Open checks that dir can be written to and deletes files past their time.
func Open(dir string, days int, loc *time.Location, log *slog.Logger) (*Log, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("log.dir: %w", err)
	}
	f, err := os.CreateTemp(dir, ".check-*")
	if err != nil {
		return nil, fmt.Errorf("log.dir can't be written to: %w", err)
	}
	f.Close()
	os.Remove(f.Name())
	l := &Log{dir: dir, days: days, loc: loc, log: log, now: time.Now}
	l.prune()
	return l, nil
}

// Write adds e, filling in its time. A failure is reported but doesn't fail
// the call: the notification has already gone.
func (l *Log) Write(e Entry) {
	now := l.now().In(l.loc)
	e.Time = now.Format(time.RFC3339)
	line, err := json.Marshal(e)
	if err == nil {
		err = l.append(filepath.Join(l.dir, prefix+now.Format(time.DateOnly)+suffix), append(line, '\n'))
	}
	if err != nil {
		l.log.Error("writing the notification log", "err", err)
	}
}

func (l *Log) append(path string, line []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(line)
	return errors.Join(err, f.Close())
}

// Prune deletes old files every hour until ctx is done.
func (l *Log) Prune(ctx context.Context) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			l.prune()
		}
	}
}

// prune keeps today's file and the days-1 before it, and leaves alone any
// file that isn't one of its own.
func (l *Log) prune() {
	oldest := l.now().In(l.loc).AddDate(0, 0, 1-l.days).Format(time.DateOnly)
	files, err := os.ReadDir(l.dir)
	if err != nil {
		l.log.Error("reading the log folder", "err", err)
		return
	}
	for _, f := range files {
		day, ok := strings.CutPrefix(f.Name(), prefix)
		day, ok2 := strings.CutSuffix(day, suffix)
		if _, err := time.Parse(time.DateOnly, day); !ok || !ok2 || err != nil || day >= oldest {
			continue
		}
		if err := os.Remove(filepath.Join(l.dir, f.Name())); err != nil {
			l.log.Error("deleting an old log", "err", err)
		}
	}
}
