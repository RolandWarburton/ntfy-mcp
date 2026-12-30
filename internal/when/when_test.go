package when

import (
	"strings"
	"testing"
	"time"
	_ "time/tzdata"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	l, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestDelivery(t *testing.T) {
	melbourne := zone(t, "Australia/Melbourne")
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, melbourne)
	for in, want := range map[string]string{
		"30m":                       "2026-12-31T10:30:00+11:00",
		"1d12h":                     "2027-01-01T22:00:00+11:00",
		"1w":                        "2027-01-07T10:00:00+11:00",
		"15s":                       "2026-12-31T10:00:15+11:00",
		"365d":                      "2027-12-31T10:00:00+11:00",
		"2027-01-15 09:00":          "2027-01-15T09:00:00+11:00",
		"2027-07-15T09:00":          "2027-07-15T09:00:00+10:00", // winter
		"2027-01-15T09:00:30":       "2027-01-15T09:00:30+11:00",
		"2027-01-15T09:00:00Z":      "2027-01-15T20:00:00+11:00",
		"2027-01-15 09:00+00:00":    "2027-01-15T20:00:00+11:00",
		"2027-04-04 02:30+10:00":    "2027-04-04T02:30:00+10:00",
		"2027-04-04T02:30:00+11:00": "2027-04-04T02:30:00+11:00",
	} {
		got, err := Delivery(in, now, melbourne)
		if err != nil || got.Format(time.RFC3339) != want {
			t.Errorf("%q = %v, %v; want %s", in, got.Format(time.RFC3339), err, want)
		}
	}
	for in, want := range map[string]string{
		"10s":                    "at least 15 seconds",
		"0m":                     "at least 15 seconds",
		"366d":                   "within 12 months",
		"999999999w":             "within 12 months",
		"999999999d999999999d":   "within 12 months",
		"2028-01-01 09:00":       "within 12 months",
		"2026-12-31 09:59":       "in the past",
		"2027-10-03 02:30":       "clocks skip it",
		"2027-04-04 02:30":       "happens twice",
		"tomorrow 9am":           "must be a duration",
		"2027-01-15":             "must be a duration",
		"2027-02-30 09:00":       "must be a duration",
		"-5m":                    "must be a duration",
		"9999999999999999999999": "must be a duration",
	} {
		if got, err := Delivery(in, now, melbourne); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q = %v, %v; want error %q", in, got, err, want)
		}
	}
}

func TestDaylightSavingEdges(t *testing.T) {
	melbourne := zone(t, "Australia/Melbourne")
	for in, want := range map[string]string{
		"2027-10-03 01:59": "2027-10-03T01:59:00+10:00",
		"2027-10-03 03:00": "2027-10-03T03:00:00+11:00",
		"2027-04-04 01:59": "2027-04-04T01:59:00+11:00",
		"2027-04-04 03:00": "2027-04-04T03:00:00+10:00",
	} {
		if got, err := DateTime(in, melbourne); err != nil || got.Format(time.RFC3339) != want {
			t.Errorf("%q = %v, %v; want %s", in, got, err, want)
		}
	}
	_, err := DateTime("2027-04-04 02:30", melbourne)
	if err == nil || !strings.Contains(err.Error(), "+11:00 for the first or +10:00 for the second") {
		t.Errorf("repeated time: %v", err)
	}
	// A half-hour change.
	if _, err := DateTime("2027-10-03 02:15", zone(t, "Australia/Lord_Howe")); err == nil {
		t.Error("Lord Howe's skipped time was accepted")
	}
}
