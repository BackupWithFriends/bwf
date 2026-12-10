package main

import (
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
)

// Easier configuration on the command line (contracts §32.4).

func presetFake(t *testing.T) (*localapitest.Server, map[string]string) {
	f, env := setFake(t)
	f.Set("GET /v1/presets", 200, localapi.PresetList{Keep: localapi.KeepPresets, What: []localapi.FolderPreset{
		{ID: "photos", Name: "Photos", Sources: []string{"/srv/photos"}, Excludes: []string{"@eaDir"}},
		{ID: "documents", Name: "Documents", Sources: []string{}, Excludes: []string{}},
		{ID: "home", Name: "Home folder", Sources: []string{"/home"}, Excludes: []string{".cache"}},
		{ID: "docker", Name: "Docker volumes", Sources: []string{}, Excludes: []string{}},
	}})
	return f, env
}

func withStdoutTerminal(t *testing.T, on bool) {
	old := stdoutIsTerminal
	t.Cleanup(func() { stdoutIsTerminal = old })
	stdoutIsTerminal = func(io.Writer) bool { return on }
}

// TestSetCreatePresetAndKeep: --preset fills the folders and exclusions
// (with --source and --exclude added), --keep the numbers (with --keep-*
// changing single ones); bad names are usage errors.
func TestSetCreatePresetAndKeep(t *testing.T) {
	withTerminal(t, false)
	f, env := presetFake(t)
	code, out, errs := runCLI(t, env, "", "set", "create", "--label", "Pics", "--preset", "photos", "--source", "/srv/more",
		"--exclude", "*.tmp", "--keep", "lean", "--keep-daily", "3", "--home-only")
	if code != 0 {
		t.Fatalf("exit %d %q", code, errs)
	}
	body := createBody(f)
	more, _ := filepath.Abs("/srv/more") // D:\srv\more on Windows
	for _, w := range []string{`"sources":["/srv/photos",` + absJSON(t, "/srv/more") + `]`, `"excludes":["@eaDir","*.tmp"]`,
		`"keep_daily":3`, `"keep_weekly":4`, `"keep_monthly":3`, `"keep_yearly":0`} {
		if !strings.Contains(body, w) {
			t.Errorf("body %s lacks %s", body, w)
		}
	}
	if !strings.Contains(out, "Photos: /srv/photos, "+more+" (leaving out @eaDir, *.tmp).") {
		t.Errorf("output %q", out)
	}
	for _, c := range []struct {
		args []string
		code int
		msg  string
	}{
		{[]string{"--preset", "music"}, 2, "--preset: use one of photos, documents, home, docker"},
		{[]string{"--preset", "documents"}, 1, "no documents folder was found on this computer; choose the folders with --source FOLDER"},
		{[]string{"--source", "/srv/x", "--keep", "forever"}, 2, "--keep: use standard or lean"},
	} {
		f, env := presetFake(t)
		code, _, errs := runCLI(t, env, "", append([]string{"set", "create", "--label", "X", "--home-only"}, c.args...)...)
		if code != c.code || !strings.Contains(errs, c.msg) {
			t.Errorf("%v: exit %d %q", c.args, code, errs)
		}
		if createBody(f) != "" {
			t.Errorf("%v: a set was created", c.args)
		}
	}
	// --keep standard alone is the default retention's numbers.
	f, env = presetFake(t)
	if code, _, errs := runCLI(t, env, "", "set", "create", "--label", "X", "--source", "/srv/x", "--keep", "standard", "--home-only"); code != 0 {
		t.Fatalf("standard: %d %q", code, errs)
	}
	if body := createBody(f); !strings.Contains(body, `"keep_monthly":12`) || !strings.Contains(body, `"keep_yearly":3`) {
		t.Errorf("standard: %s", body)
	}
}

// TestSetEditPreset: on edit, --preset replaces the folders and the
// exclusions with the preset's.
func TestSetEditPreset(t *testing.T) {
	f, env := presetFake(t)
	set := localapi.Set{ID: "0123456789abcdef0123456789abcdef", Label: "Docs", Sources: []string{"/srv/docs"}, Excludes: []string{},
		Destinations: []localapi.SetDestination{}}
	f.Set("GET /v1/sets/Docs", 200, set)
	f.Set("PUT /v1/sets/0123456789abcdef0123456789abcdef", 200, set)
	code, _, errs := runCLI(t, env, "", "set", "edit", "Docs", "--preset", "home")
	if code != 0 {
		t.Fatalf("exit %d %q", code, errs)
	}
	body := ""
	for _, c := range f.Calls() {
		if c.Method == "PUT" {
			body = c.Body
		}
	}
	if !strings.Contains(body, `"sources":["/home"]`) || !strings.Contains(body, `"excludes":[".cache"]`) {
		t.Errorf("edit body %s", body)
	}
}

// TestSetCreateSizes: at a terminal set create prints the folders' size
// and the first backup's estimate; not at a terminal, nothing.
func TestSetCreateSizes(t *testing.T) {
	withTerminal(t, true)
	withStdoutTerminal(t, true)
	f, env := presetFake(t)
	f.Set("GET /v1/sizes", 200, localapi.SizeReport{Sizes: []localapi.FolderSize{},
		Total: localapi.FolderSize{State: localapi.SizeDone, Bytes: 84e9, Files: 31000}, FirstBackupS: 3 * 3600})
	code, out, errs := runCLI(t, env, "", "set", "create", "--label", "Pics", "--preset", "photos", "--home-only")
	if code != 0 || !strings.Contains(out, "Folders: about 84 GB in 31,000 files.\nThe first backup may take about 3 hours") {
		t.Errorf("exit %d %q %q", code, out, errs)
	}
	withStdoutTerminal(t, false)
	_, out, _ = runCLI(t, env, "", "set", "create", "--label", "Pics", "--preset", "photos", "--home-only")
	if strings.Contains(out, "Folders:") {
		t.Errorf("sizes without a terminal: %q", out)
	}
}

// TestInviteAsksQuota: at a terminal without --quota, invite suggests the
// space and Enter takes it; without a terminal --quota stays required.
func TestInviteAsksQuota(t *testing.T) {
	f := localapitest.New(t)
	env := map[string]string{"BWF_SOCKET": f.Socket}
	f.Set("GET /v1/space", 200, localapi.Space{FreeBytes: 1e12, TotalBytes: 2e12, BackupsBytes: 84e9, SuggestBytes: 150e9})
	f.Set("POST /v1/invites", 200, localapi.InviteInfo{ID: "i1", Invite: "bwf1:SECRET", QuotaBytes: 150e9})
	withTerminal(t, true)
	withStdoutTerminal(t, true)
	code, out, errs := runCLI(t, env, "\n", "invite")
	if code != 0 {
		t.Fatalf("exit %d %q", code, errs)
	}
	for _, w := range []string{"Your backups on this server take about 84 GB. With room to grow, ask your friend to offer you about 150 GB.",
		"Space you offer your friend on this server [150 GB]: ", "Free on this server now: 1 TB."} {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
	body := ""
	for _, c := range f.Calls() {
		if c.Method == "POST" && c.Path == "/v1/invites" {
			body = c.Body
		}
	}
	if body != `{"quota_bytes":150000000000}` {
		t.Errorf("invite body %s", body)
	}
	withTerminal(t, false)
	if code, _, errs := runCLI(t, env, "", "invite"); code != 2 || !strings.Contains(errs, "invite needs --quota") {
		t.Errorf("not a terminal: %d %q", code, errs)
	}
}

// TestAcceptFreeSpace: at a terminal accept shows the free space and
// warns when the offer is more; it still pairs.
func TestAcceptFreeSpace(t *testing.T) {
	f := localapitest.New(t)
	env := map[string]string{"BWF_SOCKET": f.Socket}
	p := localapi.Partner{ID: "p1", Name: "Alice", DisplayName: "Alice", Connection: localapi.Connected}
	f.Set("POST /v1/accept", 200, p)
	f.Set("GET /v1/partners/p1", 200, p)
	f.Set("GET /v1/space", 200, localapi.Space{FreeBytes: 50e9, TotalBytes: 1e12})
	withStdoutTerminal(t, true)
	code, out, errs := runCLI(t, env, "bwf1:SECRET\n", "accept", "-", "--quota", "100G")
	if code != 0 || !strings.Contains(out, "Free on this server now: 50 GB.") ||
		!strings.Contains(errs, "warning: you offer 100 GB, more than the 50 GB free on this server") {
		t.Errorf("exit %d %q %q", code, out, errs)
	}
}
