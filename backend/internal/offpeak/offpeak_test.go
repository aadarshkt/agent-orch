package offpeak

import (
	"testing"
	"time"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestPeakHours(t *testing.T) {
	for _, c := range []struct {
		at   string
		peak bool
	}{
		{"2026-12-22T00:59:00Z", false}, // Tuesday
		{"2026-12-22T01:00:00Z", true},
		{"2026-12-22T03:59:00Z", true},
		{"2026-12-22T04:00:00Z", false},
		{"2026-12-22T06:30:00Z", true},
		{"2026-12-22T10:00:00Z", false},
		{"2026-12-22T15:00:00Z", false},
		{"2026-12-26T02:00:00Z", false},     // Saturday
		{"2026-12-27T07:00:00Z", false},     // Sunday
		{"2026-12-28T07:00:00Z", true},      // Monday
		{"2026-12-22T07:00:00+05:30", true}, // 01:30 UTC: other zones count in UTC
	} {
		if got := InPeak(at(c.at)); got != c.peak {
			t.Errorf("InPeak(%s) = %v, want %v", c.at, got, c.peak)
		}
	}
}

func TestHeldBeforeAndDuringPeak(t *testing.T) {
	for _, c := range []struct {
		at    string
		held  bool
		until string
	}{
		{"2026-12-22T00:29:00Z", false, ""},
		{"2026-12-22T00:30:00Z", true, "2026-12-22T04:00:00Z"}, // the lead before peak
		{"2026-12-22T02:00:00Z", true, "2026-12-22T04:00:00Z"},
		{"2026-12-22T04:00:00Z", false, ""},
		{"2026-12-22T05:29:00Z", false, ""},
		{"2026-12-22T05:30:00Z", true, "2026-12-22T10:00:00Z"},
		{"2026-12-26T05:45:00Z", false, ""}, // Saturday
	} {
		until, held := HeldUntil(at(c.at))
		if held != c.held || (held && !until.Equal(at(c.until))) {
			t.Errorf("HeldUntil(%s) = %v, %v; want %v, %s", c.at, until, held, c.held, c.until)
		}
	}
}
