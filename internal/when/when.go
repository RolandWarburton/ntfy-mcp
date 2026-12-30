// Package when turns the delivery times Claude gives into exact instants.
package when

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// MinDelay is the soonest a message can be scheduled. ntfy wants 10 seconds
// when the request reaches it; the rest allows for getting there.
const MinDelay = 15 * time.Second

var (
	duration = regexp.MustCompile(`^(?:\d{1,9}[smhdw])+$`)
	part     = regexp.MustCompile(`(\d+)([smhdw])`)
	unit     = map[string]time.Duration{
		"s": time.Second, "m": time.Minute, "h": time.Hour, "d": 24 * time.Hour, "w": 7 * 24 * time.Hour,
	}
)

// Longer than any allowed schedule, and far from overflowing a Duration.
const tooLong = 10 * 366 * 24 * time.Hour

// Duration reads whole numbers with units s, m, h, d or w, such as "30m" or "1d12h".
func Duration(s string) (time.Duration, bool) {
	if !duration.MatchString(s) {
		return 0, false
	}
	var total time.Duration
	for _, m := range part.FindAllStringSubmatch(s, -1) {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		if n > int64(tooLong/unit[m[2]]) {
			return tooLong, true
		}
		if total += time.Duration(n) * unit[m[2]]; total > tooLong {
			return tooLong, true
		}
	}
	return total, true
}

var (
	offsetLayouts = []string{"2006-01-02T15:04:05Z07:00", "2006-01-02T15:04Z07:00", "2006-01-02 15:04:05Z07:00", "2006-01-02 15:04Z07:00"}
	localLayouts  = []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02 15:04"}
)

var errFormat = errors.New(`must be a duration such as 30m, 2h or 3d, or a date and time such as 2027-01-15 09:00`)

// DateTime reads a date and time. Without an offset it is in loc; a time the
// clocks skip or repeat there is refused rather than guessed at.
func DateTime(s string, loc *time.Location) (time.Time, error) {
	for _, l := range offsetLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, nil
		}
	}
	for _, l := range localLayouts {
		if wall, err := time.Parse(l, s); err == nil {
			return local(wall, loc)
		}
	}
	return time.Time{}, errFormat
}

// local finds the instant when clocks in loc show wall (which is held as UTC).
func local(wall time.Time, loc *time.Location) (time.Time, error) {
	var found []time.Time
	for _, near := range []time.Time{wall.Add(-24 * time.Hour), wall.Add(24 * time.Hour)} {
		_, offset := near.In(loc).Zone()
		t := wall.Add(-time.Duration(offset) * time.Second).In(loc)
		if t.Format(time.DateTime) != wall.Format(time.DateTime) {
			continue
		}
		if len(found) == 0 || !found[0].Equal(t) {
			found = append(found, t)
		}
	}
	switch len(found) {
	case 0:
		return time.Time{}, fmt.Errorf("doesn't exist in %s: the clocks skip it when daylight saving starts. Pick another time", loc)
	case 1:
		return found[0], nil
	}
	return time.Time{}, fmt.Errorf("happens twice in %s, when daylight saving ends. Add an offset: %s for the first or %s for the second",
		loc, found[0].Format("-07:00"), found[1].Format("-07:00"))
}

// Delivery reads when to deliver a message: a duration from now or a date and
// time. It must be at least MinDelay and at most 12 months ahead.
func Delivery(s string, now time.Time, loc *time.Location) (time.Time, error) {
	s = strings.TrimSpace(s)
	var t time.Time
	if d, ok := Duration(s); ok {
		t = now.Add(d)
	} else {
		var err error
		if t, err = DateTime(s, loc); err != nil {
			return time.Time{}, err
		}
	}
	t = t.In(loc)
	clock := now.In(loc).Format(time.RFC3339)
	switch {
	case t.Before(now):
		return time.Time{}, fmt.Errorf("is in the past: it's %s now", clock)
	case t.Before(now.Add(MinDelay)):
		return time.Time{}, fmt.Errorf("must be at least %d seconds from now; leave it out to send straight away", int(MinDelay.Seconds()))
	case t.After(now.In(loc).AddDate(1, 0, 0)):
		return time.Time{}, fmt.Errorf("must be within 12 months: it's %s now", clock)
	}
	return t, nil
}
