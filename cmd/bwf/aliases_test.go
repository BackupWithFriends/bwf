package main

import (
	"regexp"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
)

// TestOldCommandNamesStillWork: bwf device, bwf enrol and bwf partner are
// hidden aliases of bwf client, bwf connect and bwf friend: the same
// output for the same state.
func TestOldCommandNamesStillWork(t *testing.T) {
	f := localapitest.New(t)
	env := map[string]string{"BWF_SOCKET": f.Socket}
	f.Set("GET /v1/devices", 200, localapi.DeviceList{Devices: []localapi.Device{{ID: "d1", Name: "Anna's PC"}}})
	f.Set("GET /v1/enrol", 200, localapi.DeviceEnrolment{State: "none"})
	f.Set("GET /v1/partners/Bob", 200, localapi.Partner{ID: "id-bob", Name: "Bob", DisplayName: "Bob"})
	for _, c := range []struct{ old, new []string }{
		{[]string{"device", "list", "--json"}, []string{"client", "list", "--json"}},
		{[]string{"devices", "--json"}, []string{"clients", "--json"}},
		{[]string{"enrol", "status", "--json"}, []string{"connect", "status", "--json"}},
		{[]string{"enroll", "status", "--json"}, []string{"connect", "status", "--json"}},
		{[]string{"partner", "Bob", "--json"}, []string{"friend", "Bob", "--json"}},
	} {
		oc, oo, oe := runCLI(t, env, "", c.old...)
		nc, no, ne := runCLI(t, env, "", c.new...)
		if oc != 0 || nc != 0 || oo != no || oe != ne || oo == "" {
			t.Errorf("%v: %d %q %q; %v: %d %q %q", c.old, oc, oo, oe, c.new, nc, no, ne)
		}
	}
}

// TestUsageUsesTheNewWords: the usage text names the commands client,
// connect and friend, and lists none of the old names (box, device,
// laptop, partner, enrol), which stay as hidden aliases.
func TestUsageUsesTheNewWords(t *testing.T) {
	old := regexp.MustCompile(`(?i)(^|[^-\w])(box(es)?|devices?|laptops?|partners?|enrol\w*|rendezvous)\b`)
	// --rendezvous keeps its name; --device-cap and the like are hidden aliases.
	for _, m := range old.FindAllString(usage, -1) {
		t.Errorf("usage mentions %q", m)
	}
	for _, want := range []string{"client add NAME", "connect CODE", "friend REF", "connect --forget", "backup edit --suggested"} {
		if !strings.Contains(usage, want) {
			t.Errorf("usage lacks %q", want)
		}
	}
	_, _, errs := runCLI(t, nil, "", "help")
	if old.MatchString(errs) {
		t.Errorf("help prints an old name: %s", old.FindString(errs))
	}
}

// TestOldSettingNamesStillWork: --device-cap, --device-default-quota and
// --alert-device-backup-old are the older names of --client-cap,
// --client-default-quota and --alert-client-backup-old.
func TestOldSettingNamesStillWork(t *testing.T) {
	socket, _ := startDaemonWith(t, nil)
	env := map[string]string{"BWF_SOCKET": socket}
	for _, args := range [][]string{
		{"settings", "--client-cap", "100G", "--client-default-quota", "10G", "--alert-client-backup-old", "14"},
		{"settings", "--device-cap", "100G", "--device-default-quota", "10G", "--alert-device-backup-old", "14"},
	} {
		if code, out, errs := runCLI(t, env, "", args...); code != 0 {
			t.Errorf("%v: %d %q %q", args, code, out, errs)
		}
	}
	_, out, _ := runCLI(t, env, "", "settings")
	if !strings.Contains(out, "client cap       100 GB") {
		t.Errorf("settings show:\n%s", out)
	}
}
