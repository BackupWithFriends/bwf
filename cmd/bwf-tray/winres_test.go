package main

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"unicode/utf16"

	"github.com/backupwithfriends/bwf/internal/tray/icongen"
)

// TestWindowsResource: the committed .syso files are what gen_winres.go
// writes from ok.svg, and the Go linker links them into bwf-tray.exe
// (both arches): its icon group names icons that are there, and its
// version resource says "Backup With Friends" (Windows shows that name
// for the program), read back through the relocated addresses.
func TestWindowsResource(t *testing.T) {
	svg, err := os.ReadFile("../../internal/tray/icons/ok.svg")
	if err != nil {
		t.Fatal(err)
	}
	for arch, m := range map[string]uint16{"amd64": icongen.MachineAMD64, "arm64": icongen.MachineARM64} {
		want, err := icongen.TrayWindowsResource(m, svg)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile("rsrc_windows_" + arch + ".syso")
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("rsrc_windows_%s.syso is not what gen_winres.go writes (%v): run go generate ./cmd/bwf-tray", arch, err)
		}
		if testing.Short() {
			continue
		}
		exe := filepath.Join(t.TempDir(), "bwf-tray.exe")
		cmd := exec.Command("go", "build", "-o", exe, ".")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=windows", "GOARCH="+arch)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", arch, err, out)
		}
		checkResources(t, arch, exe)
	}
}

func checkResources(t *testing.T, arch, exe string) {
	f, err := pe.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sec := f.Section(".rsrc")
	if sec == nil {
		t.Fatalf("%s: no .rsrc section", arch)
	}
	b, err := sec.Data()
	if err != nil {
		t.Fatal(err)
	}
	le := binary.LittleEndian
	// leaf follows type, id, first language to the resource's bytes.
	leaf := func(typ, id uint32) []byte {
		off := uint32(0)
		for _, want := range []uint32{typ, id, 0} {
			n := int(le.Uint16(b[off+12:])) + int(le.Uint16(b[off+14:]))
			found := false
			for k := range n {
				e := off + 16 + uint32(8*k)
				if want == 0 || le.Uint32(b[e:]) == want {
					off, found = le.Uint32(b[e+4:])&^0x80000000, true
					break
				}
			}
			if !found {
				return nil
			}
		}
		rva, size := le.Uint32(b[off:]), le.Uint32(b[off+4:])
		start := rva - sec.VirtualAddress
		if rva < sec.VirtualAddress || int(start+size) > len(b) {
			t.Fatalf("%s: resource %d/%d at RVA %#x outside .rsrc (%#x): not relocated", arch, typ, id, rva, sec.VirtualAddress)
		}
		return b[start : start+size]
	}
	v := leaf(16, 1)
	name := utf16.Encode([]rune("Backup With Friends"))
	nb := make([]byte, 2*len(name))
	for i, c := range name {
		le.PutUint16(nb[2*i:], c)
	}
	if !bytes.Contains(v, nb) {
		t.Errorf("%s: the version resource lacks FileDescription", arch)
	}
	g := leaf(14, 1)
	if len(g) < 6 || int(le.Uint16(g[4:])) != len(icongen.TrayIconSizes) {
		t.Fatalf("%s: icon group %x", arch, g)
	}
	for i := range len(icongen.TrayIconSizes) {
		e := g[6+14*i:]
		ic := leaf(3, uint32(le.Uint16(e[12:])))
		if ic == nil || uint32(len(ic)) != le.Uint32(e[8:]) {
			t.Errorf("%s: icon %d missing or of the wrong size", arch, i)
		}
	}
}
