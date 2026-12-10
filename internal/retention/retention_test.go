package retention

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

func ts(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", s, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func snaps(t *testing.T, times ...string) []Snapshot {
	out := make([]Snapshot, len(times))
	for i, s := range times {
		out[i] = Snapshot{ID: fmt.Sprintf("s%02d", i), Time: ts(t, s)}
	}
	return out
}

func TestPlanTables(t *testing.T) {
	cases := []struct {
		name  string
		snaps []Snapshot
		p     Policy
		keep  []string
	}{
		{"empty", nil, Policy{Daily: 7}, []string{}},
		{"single", snaps(t, "2026-01-01 10:00"), Policy{Daily: 1}, []string{"s00"}},
		{"daily two per day", snaps(t, "2026-01-01 10:00", "2026-01-01 12:00", "2026-01-02 10:00", "2026-01-02 12:00"),
			Policy{Daily: 7}, []string{"s03", "s01", "s00"}}, // oldest kept: buckets left
		{"daily exact count", snaps(t, "2026-01-01 10:00", "2026-01-01 12:00", "2026-01-02 10:00", "2026-01-02 12:00"),
			Policy{Daily: 2}, []string{"s03", "s01"}},
		{"daily fewer days than N keeps the oldest", snaps(t, "2026-01-01 08:00", "2026-01-01 09:00", "2026-01-01 10:00"),
			Policy{Daily: 3}, []string{"s02", "s00"}},
		{"gap", snaps(t, "2026-01-01 10:00", "2026-01-10 10:00", "2026-01-20 10:00", "2026-01-20 11:00"),
			Policy{Daily: 2}, []string{"s03", "s01"}},
		{"iso week across the year", snaps(t, "2020-12-28 10:00", "2021-01-01 10:00", "2021-01-03 10:00", "2021-01-04 10:00"),
			Policy{Weekly: 2}, []string{"s03", "s02"}}, // 2020-12-28..2021-01-03 is ISO week 2020-53
		{"year boundary monthly and yearly", snaps(t, "2024-11-15 10:00", "2024-12-31 23:00", "2025-01-01 01:00", "2025-01-20 10:00"),
			Policy{Monthly: 2, Yearly: 1}, []string{"s03", "s01"}},
		{"only yearly", snaps(t, "2023-03-01 10:00", "2024-03-01 10:00", "2024-06-01 10:00", "2025-03-01 10:00"),
			Policy{Yearly: 10}, []string{"s03", "s02", "s00"}},
		{"ties by id", []Snapshot{{"b", ts(t, "2026-01-01 10:00")}, {"a", ts(t, "2026-01-01 10:00")}, {"c", ts(t, "2025-01-01 10:00")}},
			Policy{Daily: 1}, []string{"a"}},
	}
	for _, c := range cases {
		keep, forget := Plan(c.snaps, c.p, time.UTC)
		if !slices.Equal(keep, c.keep) {
			t.Errorf("%s: keep %v, want %v", c.name, keep, c.keep)
		}
		if len(keep)+len(forget) != len(c.snaps) {
			t.Errorf("%s: %d kept + %d forgotten != %d", c.name, len(keep), len(forget), len(c.snaps))
		}
		for _, id := range keep {
			if slices.Contains(forget, id) {
				t.Errorf("%s: %s both kept and forgotten", c.name, id)
			}
		}
		if len(c.snaps) > 0 && len(keep) == 0 {
			t.Errorf("%s: forgot every snapshot", c.name)
		}
	}
}

// TestPlanUsesLocation: buckets are days in loc, not in UTC. 23:30 and
// 00:30 UTC are the same day in UTC-5 but not in UTC (the mutant).
func TestPlanUsesLocation(t *testing.T) {
	loc := time.FixedZone("UTC-5", -5*3600)
	s := snaps(t, "2026-03-01 23:30", "2026-03-02 00:30")
	keep, _ := Plan(s, Policy{Daily: 1}, loc)
	if !slices.Equal(keep, []string{"s01"}) {
		t.Fatalf("keep %v: buckets were not in loc", keep)
	}
	keep, _ = Plan(s, Policy{Daily: 1}, time.UTC)
	if !slices.Equal(keep, []string{"s01"}) {
		t.Fatalf("keep %v", keep)
	}
	keep, _ = Plan(s, Policy{Daily: 2}, loc)
	// Same local day: the second is kept only as the oldest with counts left.
	if !slices.Equal(keep, []string{"s01", "s00"}) {
		t.Fatalf("keep %v", keep)
	}
	east := time.FixedZone("UTC+3", 3*3600)
	s2 := snaps(t, "2026-03-01 20:30", "2026-03-01 21:30", "2026-03-01 22:30")
	// In UTC+3, 21:30 UTC is 00:30 on 2 March: three snapshots on two days.
	keep, _ = Plan(s2, Policy{Daily: 1}, east)
	if !slices.Equal(keep, []string{"s02"}) {
		t.Fatalf("keep %v", keep)
	}
	keep, forget := Plan(s2, Policy{Daily: 5}, east)
	if !slices.Equal(keep, []string{"s02", "s00"}) || !slices.Equal(forget, []string{"s01"}) {
		t.Fatalf("keep %v forget %v: in UTC the plan would keep s02, s00 too, but s01 and s02 share a day only in UTC+3", keep, forget)
	}
}

// TestPlanAgainstRestic compares Plan with restic 0.18's own forget on
// real repositories (contracts §24.10: restic's output wins).
func TestPlanAgainstRestic(t *testing.T) {
	bin := os.Getenv("BWF_RESTIC")
	if bin == "" {
		t.Skip("BWF_RESTIC is not set")
	}
	zone := "Europe/Berlin" // a zone with DST, so offsets differ by season
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Skipf("no time zone data: %v", err)
	}
	if runtime.GOOS == "windows" {
		// Go on Windows ignores TZ: restic uses the system zone, as bwfd
		// does (time.Local), so compare in that.
		loc = time.Local
	}
	layouts := map[string][]string{
		"boundaries": {
			"2020-12-27 10:00", "2020-12-28 09:00", "2020-12-31 23:30", "2021-01-01 00:30", "2021-01-03 22:00",
			"2021-01-04 07:00", "2021-01-04 08:00", "2021-02-28 12:00", "2021-03-01 01:00", "2021-03-28 01:30",
			"2021-03-28 03:30", "2021-06-30 23:59", "2021-07-01 00:01", "2021-12-31 12:00", "2022-01-01 12:00",
			"2022-01-02 12:00", "2022-01-03 12:00",
		},
		"gaps": {
			"2025-01-05 10:00", "2025-02-11 10:00", "2025-02-11 15:00", "2025-02-12 10:00", "2025-05-01 08:00",
			"2025-05-01 09:00", "2025-05-02 08:00", "2025-11-30 23:00", "2026-01-01 00:10", "2026-01-01 00:20",
			"2026-01-01 00:30",
		},
	}
	policies := []Policy{
		{Daily: 1}, {Daily: 3}, {Daily: 7}, {Daily: 30}, {Weekly: 2}, {Weekly: 10}, {Monthly: 3}, {Monthly: 24},
		{Yearly: 1}, {Yearly: 10}, {Daily: 2, Weekly: 2, Monthly: 2, Yearly: 2}, {Daily: 7, Weekly: 4, Monthly: 12, Yearly: 5},
	}
	for name, times := range layouts {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			repo := filepath.Join(dir, "repo")
			src := filepath.Join(dir, "src")
			if err := os.MkdirAll(src, 0o700); err != nil {
				t.Fatal(err)
			}
			os.WriteFile(filepath.Join(src, "f"), []byte("x"), 0o600)
			env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "USER=bwf", "TZ=" + zone,
				"RESTIC_PASSWORD=test", "RESTIC_REPOSITORY=" + repo, "RESTIC_CACHE_DIR=" + filepath.Join(dir, "cache")}
			run := func(args ...string) []byte {
				cmd := exec.Command(bin, args...)
				cmd.Env = env
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("restic %v: %v %s", args, err, out)
				}
				return out
			}
			run("init", "--repository-version", "2")
			for _, s := range times {
				run("backup", "--quiet", "--host", "laptop-a", "--time", s+":00", src)
			}
			var listed []struct {
				ID   string    `json:"id"`
				Time time.Time `json:"time"`
			}
			if err := json.Unmarshal(run("snapshots", "--json", "--no-lock"), &listed); err != nil {
				t.Fatal(err)
			}
			in := make([]Snapshot, len(listed))
			for i, s := range listed {
				in[i] = Snapshot{ID: s.ID, Time: s.Time}
			}
			for _, p := range policies {
				args := []string{"forget", "--dry-run", "--json", "--no-lock", "--group-by", ""}
				for flag, n := range map[string]int{"--keep-daily": p.Daily, "--keep-weekly": p.Weekly, "--keep-monthly": p.Monthly, "--keep-yearly": p.Yearly} {
					if n > 0 {
						args = append(args, flag, fmt.Sprint(n))
					}
				}
				var groups []struct {
					Keep []struct {
						ID string `json:"id"`
					} `json:"keep"`
				}
				if err := json.Unmarshal(run(args...), &groups); err != nil || len(groups) != 1 {
					t.Fatalf("forget output: %v (%d groups)", err, len(groups))
				}
				var want []string
				for _, k := range groups[0].Keep {
					want = append(want, k.ID)
				}
				got, _ := Plan(in, p, loc)
				slices.Sort(want)
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Errorf("%+v: Plan keeps %d %v, restic keeps %d %v", p, len(got), got, len(want), want)
				}
			}
		})
	}
}
