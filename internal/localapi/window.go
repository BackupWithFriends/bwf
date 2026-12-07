package localapi

// A device's backup window (contracts §25.5): the schedule's "at" is the
// window's start and its jitter the window's length, so "start between
// 10:00 and 12:00" is at 10:00 with a jitter of 2 hours. These helpers
// turn one form into the other for the CLI and the web pages.

import (
	"errors"
	"fmt"
	"time"
)

// MaxDeviceWindowS is the longest window, 12 hours (state.MaxDeviceWindow).
const MaxDeviceWindowS = 12 * 3600

// parseClock parses "HH:MM" (00:00 to 23:59) to minutes after midnight.
func parseClock(s string) (int, error) {
	t, err := time.Parse("15:04", s)
	if err != nil || len(s) != 5 {
		return 0, fmt.Errorf("%q is not a time of day: use HH:MM, for example 09:30", s)
	}
	return t.Hour()*60 + t.Minute(), nil
}

// ParseWindow turns "start between FROM and UNTIL" into a schedule's at
// and jitter_s. UNTIL may be past midnight (22:00 to 01:00 is 3 hours);
// the same time twice is a window of 0 (the run starts at FROM). The
// window is at most 12 hours; the interval check (less than it) is the
// daemon's.
func ParseWindow(from, until string) (at string, jitterS int64, err error) {
	f, err := parseClock(from)
	if err != nil {
		return "", 0, err
	}
	u, err := parseClock(until)
	if err != nil {
		return "", 0, err
	}
	length := (u - f + 24*60) % (24 * 60)
	if int64(length)*60 > MaxDeviceWindowS {
		return "", 0, errors.New("the window is longer than 12 hours")
	}
	return from, int64(length) * 60, nil
}

// WindowEnd is the end of a window starting at at ("HH:MM") and lasting
// jitterS seconds, as "HH:MM" (whole minutes; "" if at is not a time).
func WindowEnd(at string, jitterS int64) string {
	f, err := parseClock(at)
	if err != nil {
		return ""
	}
	e := (f + int(jitterS/60)) % (24 * 60)
	return fmt.Sprintf("%02d:%02d", e/60, e%60)
}
