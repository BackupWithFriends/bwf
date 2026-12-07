package localapi

import "testing"

func TestParseWindow(t *testing.T) {
	for _, c := range []struct {
		from, until string
		at          string
		jitter      int64
		bad         bool
	}{
		{"10:00", "12:00", "10:00", 7200, false},
		{"22:00", "01:00", "22:00", 3 * 3600, false},
		{"09:30", "09:30", "09:30", 0, false},
		{"08:00", "20:00", "08:00", 12 * 3600, false},
		{"08:00", "20:01", "", 0, true}, // more than 12 hours
		{"8:00", "10:00", "", 0, true},
		{"24:00", "01:00", "", 0, true},
		{"10:00", "1000", "", 0, true},
	} {
		at, j, err := ParseWindow(c.from, c.until)
		if (err != nil) != c.bad || (!c.bad && (at != c.at || j != c.jitter)) {
			t.Errorf("ParseWindow(%q, %q) = %q, %d, %v", c.from, c.until, at, j, err)
		}
		if !c.bad {
			if end := WindowEnd(at, j); end != c.until {
				t.Errorf("WindowEnd(%q, %d) = %q, want %q", at, j, end, c.until)
			}
		}
	}
	if WindowEnd("x", 60) != "" {
		t.Error("WindowEnd of a bad time")
	}
}
