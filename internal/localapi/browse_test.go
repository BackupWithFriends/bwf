package localapi

import "testing"

// TestSuggestQuota: backups × 1.5 rounded up to a friendly size, at least
// 10 GB (contracts §32.3).
func TestSuggestQuota(t *testing.T) {
	for _, c := range []struct{ in, want uint64 }{
		{0, 0},
		{1, 10e9},
		{6e9, 10e9},
		{7e9, 15e9},
		{84e9, 150e9},
		{100e9, 150e9},
		{101e9, 200e9},
		{400e9, 750e9},
		{1.2e12, 2e12},
		{2.1e12, 5e12},
	} {
		if got := SuggestQuota(c.in); got != c.want {
			t.Errorf("SuggestQuota(%d) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestSizeText(t *testing.T) {
	for _, c := range []struct {
		in   FolderSize
		want string
	}{
		{FolderSize{State: SizeDone, Bytes: 84e9, Files: 31000}, "about 84 GB in 31,000 files"},
		{FolderSize{State: SizeCapped, Bytes: 1.2e12, Files: 1e6}, "more than 1.2 TB in more than 1,000,000 files"},
		{FolderSize{State: SizeCounting}, "counting…"},
		{FolderSize{State: SizeCounting, Bytes: 2e9, Files: 1}, "counting… (2 GB in 1 file so far)"},
		{FolderSize{State: SizeError}, ""},
	} {
		if got := SizeText(c.in); got != c.want {
			t.Errorf("SizeText(%+v) = %q, want %q", c.in, got, c.want)
		}
	}
	for _, c := range []struct {
		s    int64
		want string
	}{{30, "less than a minute"}, {60, "about 1 minute"}, {1200, "about 20 minutes"}, {3 * 3600, "about 3 hours"}, {72 * 3600, "about 3 days"}} {
		if got := DurationText(c.s); got != c.want {
			t.Errorf("DurationText(%d) = %q, want %q", c.s, got, c.want)
		}
	}
}

func TestKeepPresetOf(t *testing.T) {
	if got := KeepPresetOf(SetRetention{KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 12, KeepYearly: 3}); got != KeepStandard {
		t.Errorf("standard: %s", got)
	}
	if got := KeepPresetOf(SetRetention{KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 3}); got != KeepLean {
		t.Errorf("lean: %s", got)
	}
	if got := KeepPresetOf(SetRetention{KeepDaily: 1}); got != KeepCustom {
		t.Errorf("custom: %s", got)
	}
}
