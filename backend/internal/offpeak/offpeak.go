// Package offpeak knows when Command Code's DeepSeek models charge peak
// rates, so the runner can keep new work out of those hours and the gateway
// and reports can tell peak calls from the rest.
//
// Peak is 01:00-04:00 and 06:00-10:00 UTC, Monday to Friday: 7 hours a day at
// double the price (commandcode.ai/docs/resources/pricing-limits, checked
// 2026-12-22). Weekends are off-peak all day.
package offpeak

import "time"

// EnvVar turns on off-peak-only running: when "1" or "true", the runner
// starts no new trial during peak hours or in the Lead before them.
const EnvVar = "OFF_PEAK_ONLY"

// Lead is how long before peak hours the runner stops starting trials, so
// a trial started just before (they time out at 20-30 minutes) ends off-peak.
const Lead = 30 * time.Minute

// window is a peak period within one UTC day, in hours.
type window struct{ start, end int }

var windows = []window{{1, 4}, {6, 10}}

// Describe is the peak schedule in words, for logs.
const Describe = "Mon-Fri 01:00-04:00 and 06:00-10:00 UTC"

// InPeak reports whether t falls in peak hours.
func InPeak(t time.Time) bool {
	_, ok := heldUntil(t.UTC(), 0)
	return ok
}

// HeldUntil reports whether new work should wait at t, and if so until when:
// during peak hours or within Lead before them.
func HeldUntil(t time.Time) (time.Time, bool) { return heldUntil(t.UTC(), Lead) }

func heldUntil(t time.Time, lead time.Duration) (time.Time, bool) {
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	if wd := day.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return time.Time{}, false
	}
	for _, w := range windows {
		start := day.Add(time.Duration(w.start)*time.Hour - lead)
		end := day.Add(time.Duration(w.end) * time.Hour)
		if !t.Before(start) && t.Before(end) {
			return end, true
		}
	}
	return time.Time{}, false
}
