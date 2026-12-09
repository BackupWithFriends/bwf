package localapi

import (
	"fmt"
	"strconv"
	"time"
)

// RunProgress is a running backup's progress (contracts §28.5), from
// restic's status lines. The totals grow while restic still scans.
type RunProgress struct {
	FilesDone   uint64    `json:"files_done"`
	FilesTotal  uint64    `json:"files_total"`
	BytesDone   uint64    `json:"bytes_done"`
	BytesTotal  uint64    `json:"bytes_total"`
	SecondsLeft int64     `json:"seconds_left,omitempty"` // restic's estimate; 0 unknown
	UpdatedAt   time.Time `json:"updated_at"`
}

// FormatCount prints n with "," between groups of three digits ("1,234").
func FormatCount(n uint64) string {
	s := strconv.FormatUint(n, 10)
	if len(s) <= 3 {
		return s
	}
	out := make([]byte, 0, len(s)+len(s)/3)
	first := len(s) % 3
	if first == 0 {
		first = 3
	}
	out = append(out, s[:first]...)
	for i := first; i < len(s); i += 3 {
		out = append(out, ',')
		out = append(out, s[i:i+3]...)
	}
	return string(out)
}

// ProgressText is the shared one-line form of a running backup's
// progress: "2.1 GB of 8.4 GB (25%), 1,234 of 5,678 files, about 12
// minutes left". It is "2.1 GB so far, 1,234 files" while the total is
// not known.
func ProgressText(p RunProgress) string {
	s := ProgressBytes(p)
	if p.BytesTotal > 0 {
		s += fmt.Sprintf(" (%d%%)", ProgressPercent(p))
	}
	s += ", " + ProgressFiles(p)
	if left := ProgressLeft(p); left != "" {
		s += ", " + left
	}
	return s
}

// ProgressBytes is "2.1 GB of 8.4 GB", or "2.1 GB so far" while the total
// is not known (the tray's headline uses it).
func ProgressBytes(p RunProgress) string {
	if p.BytesTotal == 0 {
		return FormatQuota(p.BytesDone) + " so far"
	}
	return FormatQuota(p.BytesDone) + " of " + FormatQuota(p.BytesTotal)
}

// ProgressPercent is bytes done of the total, rounded down and at most 99
// (the backup is not done until restic says so); 0 when the total is not
// known.
func ProgressPercent(p RunProgress) int {
	if p.BytesTotal == 0 {
		return 0
	}
	done := min(p.BytesDone, p.BytesTotal)
	// done*100 could overflow for totals above 184 PB; divide first then.
	var pct uint64
	if done <= ^uint64(0)/100 {
		pct = done * 100 / p.BytesTotal
	} else {
		pct = done / (p.BytesTotal / 100)
	}
	return int(min(pct, 99))
}

// ProgressFiles is "1,234 of 5,678 files", or "1,234 files" while the
// total is not known.
func ProgressFiles(p RunProgress) string {
	if p.FilesTotal == 0 {
		return FormatCount(p.FilesDone) + plural(p.FilesDone, " file", " files")
	}
	return FormatCount(p.FilesDone) + " of " + FormatCount(p.FilesTotal) + plural(p.FilesTotal, " file", " files")
}

// ProgressLeft is restic's estimate of the time left in words: "about a
// minute left" under 90 seconds, "about N minutes left" under 90 minutes,
// else "about N hours left" (N rounded); "" when not known.
func ProgressLeft(p RunProgress) string {
	s := p.SecondsLeft
	switch {
	case s <= 0:
		return ""
	case s < 90:
		return "about a minute left"
	case s < 90*60:
		return fmt.Sprintf("about %d minutes left", (s+30)/60)
	default:
		return fmt.Sprintf("about %d hours left", (s+1800)/3600)
	}
}

func plural(n uint64, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
