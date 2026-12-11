//go:build ignore

// gen_winres writes rsrc_windows_amd64.syso and rsrc_windows_arm64.syso:
// bwf-tray's icon (the tray's "ok" icon, as on Linux) and its version
// resource, which the Go linker links into bwf-tray.exe. Run it with:
// go generate ./cmd/bwf-tray
package main

import (
	"fmt"
	"os"

	"github.com/backupwithfriends/bwf/internal/tray/icongen"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gen_winres:", err)
		os.Exit(1)
	}
}

func run() error {
	svg, err := os.ReadFile("../../internal/tray/icons/ok.svg")
	if err != nil {
		return err
	}
	for arch, m := range map[string]uint16{"amd64": icongen.MachineAMD64, "arm64": icongen.MachineARM64} {
		b, err := icongen.TrayWindowsResource(m, svg)
		if err != nil {
			return err
		}
		if err := os.WriteFile("rsrc_windows_"+arch+".syso", b, 0o644); err != nil {
			return err
		}
	}
	return nil
}
