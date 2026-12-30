package server

import (
	"slices"
	"sync"
	"time"
)

// limiter allows max sends in any hour. It lives in memory, so a restart clears it.
type limiter struct {
	max  int
	mu   sync.Mutex
	sent []time.Time // the last hour's, oldest first
}

// take uses up one send, or returns when the next is allowed.
func (l *limiter) take(now time.Time) (retry time.Time, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sent = slices.DeleteFunc(l.sent, func(t time.Time) bool { return !now.Before(t.Add(time.Hour)) })
	if len(l.sent) >= l.max {
		return l.sent[0].Add(time.Hour), false
	}
	l.sent = append(l.sent, now)
	return time.Time{}, true
}

// give returns a send taken at t that never happened.
func (l *limiter) give(t time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if i := slices.IndexFunc(l.sent, t.Equal); i >= 0 {
		l.sent = slices.Delete(l.sent, i, i+1)
	}
}
