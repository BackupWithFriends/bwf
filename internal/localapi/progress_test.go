package localapi

import "testing"

func TestProgressText(t *testing.T) {
	for _, c := range []struct {
		n    uint64
		want string
	}{{0, "0"}, {7, "7"}, {999, "999"}, {1000, "1,000"}, {1234, "1,234"}, {123456, "123,456"}, {1234567, "1,234,567"}, {18446744073709551615, "18,446,744,073,709,551,615"}} {
		if got := FormatCount(c.n); got != c.want {
			t.Errorf("FormatCount(%d) = %q, want %q", c.n, got, c.want)
		}
	}
	for _, c := range []struct {
		name string
		p    RunProgress
		want string
	}{
		{"full", RunProgress{FilesDone: 1234, FilesTotal: 5678, BytesDone: 2_100_000_000, BytesTotal: 8_400_000_000, SecondsLeft: 720},
			"2.1 GB of 8.4 GB (25%), 1,234 of 5,678 files, about 12 minutes left"},
		{"no total", RunProgress{FilesDone: 1234, BytesDone: 2_100_000_000},
			"2.1 GB so far, 1,234 files"},
		{"capped at 99", RunProgress{FilesDone: 10, FilesTotal: 10, BytesDone: 1000, BytesTotal: 1000},
			"1 KB of 1 KB (99%), 10 of 10 files"},
		{"rounded down", RunProgress{FilesDone: 1, FilesTotal: 1, BytesDone: 999, BytesTotal: 1000, SecondsLeft: 1},
			"999 B of 1 KB (99%), 1 of 1 file, about a minute left"},
		{"start", RunProgress{BytesTotal: 5_000_000}, "0 B of 5 MB (0%), 0 files"},
		{"89 s", RunProgress{BytesDone: 1, BytesTotal: 200, SecondsLeft: 89}, "1 B of 200 B (0%), 0 files, about a minute left"},
		{"90 s", RunProgress{BytesDone: 1, BytesTotal: 200, SecondsLeft: 90}, "1 B of 200 B (0%), 0 files, about 2 minutes left"},
		{"149 s", RunProgress{BytesDone: 1, BytesTotal: 200, SecondsLeft: 149}, "1 B of 200 B (0%), 0 files, about 2 minutes left"},
		{"150 s", RunProgress{BytesDone: 1, BytesTotal: 200, SecondsLeft: 150}, "1 B of 200 B (0%), 0 files, about 3 minutes left"},
		{"89 min", RunProgress{BytesDone: 1, BytesTotal: 200, SecondsLeft: 89*60 + 59}, "1 B of 200 B (0%), 0 files, about 90 minutes left"},
		{"90 min", RunProgress{BytesDone: 1, BytesTotal: 200, SecondsLeft: 90 * 60}, "1 B of 200 B (0%), 0 files, about 2 hours left"},
		{"2.4 h", RunProgress{BytesDone: 1, BytesTotal: 200, SecondsLeft: 2*3600 + 1799}, "1 B of 200 B (0%), 0 files, about 2 hours left"},
		{"2.5 h", RunProgress{BytesDone: 1, BytesTotal: 200, SecondsLeft: 2*3600 + 1800}, "1 B of 200 B (0%), 0 files, about 3 hours left"},
		{"done above total", RunProgress{BytesDone: 3000, BytesTotal: 2000}, "3 KB of 2 KB (99%), 0 files"},
	} {
		if got := ProgressText(c.p); got != c.want {
			t.Errorf("%s: ProgressText = %q, want %q", c.name, got, c.want)
		}
	}
	if got := ProgressPercent(RunProgress{BytesDone: 1 << 63, BytesTotal: 1<<64 - 1}); got != 50 {
		t.Errorf("ProgressPercent of a huge total = %d, want 50", got)
	}
}
