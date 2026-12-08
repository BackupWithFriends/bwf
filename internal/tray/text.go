package tray

import (
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Text rules (contracts §26.5.2).

// Lengths, in runes, of text from the daemon and of the tooltip.
const (
	maxText    = 60
	maxDetail  = 120 // the detail and help lines (contracts §28.1.4)
	maxName    = 40
	maxTooltip = 120
)

// when says a time in words, in loc, with a 24-hour clock: "today at
// 15:04", "yesterday at 15:04", "tomorrow at 15:04", "on Monday at
// 15:04" within 6 days either way, "on 3 Dec at 15:04" in the same year,
// else "on 3 Dec 2025".
func when(t, now time.Time, loc *time.Location) string {
	if t.IsZero() {
		return "never"
	}
	t, now = t.In(loc), now.In(loc)
	clock := t.Format("15:04")
	days := dayNumber(t) - dayNumber(now)
	switch {
	case days == 0:
		return "today at " + clock
	case days == -1:
		return "yesterday at " + clock
	case days == 1:
		return "tomorrow at " + clock
	case days >= -6 && days <= 6:
		return "on " + t.Format("Monday") + " at " + clock
	case t.Year() == now.Year():
		return "on " + t.Format("2 Jan") + " at " + clock
	}
	return "on " + t.Format("2 Jan 2006")
}

// dayNumber counts calendar days (of t's own location), so that "today"
// and "yesterday" follow the date, not 24-hour spans.
func dayNumber(t time.Time) int {
	y, m, d := t.Date()
	return int(time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400)
}

// clean makes text from the daemon safe to show in a menu or a tooltip:
// runs of white space (newlines and tabs included) become one space;
// the other C0 and C1 control characters, the line and paragraph separators and the
// bidirectional controls are removed, and the result is cut to max runes
// with "…". A friend's display name can reach the tray inside a warning
// message.
func clean(s string, max int) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case r == utf8.RuneError:
			continue
		case r == '\t' || r == '\n' || r == '\v' || r == '\f' || r == '\r' ||
			(unicode.IsSpace(r) && !unicode.IsControl(r) && r != '\u2028' && r != '\u2029'):
			space = true // ASCII white space and the Unicode spaces
			continue
		case unicode.IsControl(r), r == '\u2028', r == '\u2029',
			r >= '\u202a' && r <= '\u202e', r >= '\u2066' && r <= '\u2069',
			r == '\u200e', r == '\u200f', r == '\u061c':
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	return cut(b.String(), max)
}

// cut shortens s to at most max runes, the last being "…" when cut.
func cut(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return strings.TrimRight(string(r[:max-1]), " ") + "…"
}

// plural is "1 warning" or "3 warnings".
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

// cutStart shortens s to at most max runes by cutting its start, with "…"
// first (a path keeps its end, where the file is).
func cutStart(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return "…" + string(r[len(r)-(max-1):])
}

// cleanBytes is clean, cut to at most max bytes as well.
func cleanBytes(s string, max int) string {
	s = clean(s, max)
	for len(s) > max {
		r := []rune(s)
		s = string(r[:len(r)-2]) + "…"
	}
	return s
}
