package icongen

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/png"
	"slices"
	"unicode/utf16"
)

// COFF machine types of the Windows objects WindowsResource writes.
const (
	MachineAMD64 = 0x8664
	MachineARM64 = 0xaa64
)

// Resource types and the language of every resource written.
const (
	rtIcon      = 3
	rtGroupIcon = 14
	rtVersion   = 16
	langEnUS    = 0x0409
)

// WindowsResource returns a COFF object (a .syso file, which the Go
// linker links into a Windows program) holding one icon of the given
// square frames, the program's icon in Explorer and the Start menu, and
// a version resource with the given strings (FileDescription is the name
// Windows shows for the program). Frames of 256 pixels are stored as
// PNG, others as 32-bit DIBs. The output depends only on its inputs.
func WindowsResource(machine uint16, frames []*image.NRGBA, strs [][2]string) ([]byte, error) {
	var relocType uint16
	switch machine {
	case MachineAMD64:
		relocType = 3 // IMAGE_REL_AMD64_ADDR32NB
	case MachineARM64:
		relocType = 2 // IMAGE_REL_ARM64_ADDR32NB
	default:
		return nil, errors.New("icongen: unknown machine")
	}
	type res struct {
		typ, id uint32
		data    []byte
	}
	var list []res
	le := binary.LittleEndian
	var group bytes.Buffer
	binary.Write(&group, le, [3]uint16{0, 1, uint16(len(frames))})
	for i, img := range frames {
		w := img.Rect.Dx()
		var data []byte
		if w == 256 {
			var b bytes.Buffer
			if err := png.Encode(&b, img); err != nil {
				return nil, err
			}
			data = b.Bytes()
		} else {
			ico, err := EncodeICO([]*image.NRGBA{img})
			if err != nil {
				return nil, err
			}
			data = ico[6+16:]
		}
		dim := byte(w)
		if w == 256 {
			dim = 0
		}
		// GRPICONDIRENTRY: 14 bytes, the frame's resource id in place of
		// the ICO file's offset.
		group.Write([]byte{dim, dim, 0, 0})
		binary.Write(&group, le, [2]uint16{1, 32})
		binary.Write(&group, le, uint32(len(data)))
		binary.Write(&group, le, uint16(i+1))
		list = append(list, res{rtIcon, uint32(i + 1), data})
	}
	list = append(list, res{rtGroupIcon, 1, group.Bytes()}, res{rtVersion, 1, versionInfo(strs)})

	// The resource directory: root (types), one directory per type (ids),
	// one per id (its one language), then the data entries, then the data.
	types := []uint32{}
	for _, r := range list {
		if !slices.Contains(types, r.typ) {
			types = append(types, r.typ)
		}
	}
	slices.Sort(types)
	byType := map[uint32][]int{}
	for i, r := range list {
		byType[r.typ] = append(byType[r.typ], i)
	}
	dirSize := func(n int) int { return 16 + 8*n }
	off := dirSize(len(types))
	typeOff := map[uint32]int{}
	for _, t := range types {
		typeOff[t] = off
		off += dirSize(len(byType[t]))
	}
	idOff := make([]int, len(list))
	for _, t := range types {
		for _, i := range byType[t] {
			idOff[i] = off
			off += dirSize(1)
		}
	}
	entryOff := make([]int, len(list))
	for i := range list {
		entryOff[i] = off
		off += 16
	}
	dataOff := make([]int, len(list))
	for i, r := range list {
		off = (off + 7) &^ 7
		dataOff[i] = off
		off += len(r.data)
	}
	sec := make([]byte, (off+7)&^7)
	dir := func(at, n int) {
		le.PutUint16(sec[at+14:], uint16(n)) // NumberOfIdEntries
	}
	entry := func(at, k int, id uint32, target int, sub bool) {
		p := at + 16 + 8*k
		le.PutUint32(sec[p:], id)
		v := uint32(target)
		if sub {
			v |= 0x80000000
		}
		le.PutUint32(sec[p+4:], v)
	}
	dir(0, len(types))
	for k, t := range types {
		entry(0, k, t, typeOff[t], true)
		dir(typeOff[t], len(byType[t]))
		for j, i := range byType[t] {
			entry(typeOff[t], j, list[i].id, idOff[i], true)
			dir(idOff[i], 1)
			entry(idOff[i], 0, langEnUS, entryOff[i], false)
		}
	}
	var relocs []int
	for i, r := range list {
		le.PutUint32(sec[entryOff[i]:], uint32(dataOff[i])) // + the section's RVA, by relocation
		le.PutUint32(sec[entryOff[i]+4:], uint32(len(r.data)))
		relocs = append(relocs, entryOff[i])
		copy(sec[dataOff[i]:], r.data)
	}

	var out bytes.Buffer
	const headers = 20 + 40
	relocAt := headers + len(sec)
	symAt := relocAt + 10*len(relocs)
	binary.Write(&out, le, struct {
		Machine, NumberOfSections         uint16
		TimeDateStamp, PointerToSymbolTab uint32
		NumberOfSymbols                   uint32
		SizeOfOptionalHeader, Chars       uint16
	}{machine, 1, 0, uint32(symAt), 1, 0, 0})
	binary.Write(&out, le, struct {
		Name                                 [8]byte
		VirtualSize, VirtualAddress          uint32
		SizeOfRawData, PointerToRawData      uint32
		PointerToRelocations, PointerToLines uint32
		NumberOfRelocations, NumberOfLines   uint16
		Characteristics                      uint32
	}{[8]byte{'.', 'r', 's', 'r', 'c'}, 0, 0, uint32(len(sec)), headers, uint32(relocAt), 0, uint16(len(relocs)), 0,
		0x40000040}) // initialized data, readable
	out.Write(sec)
	for _, at := range relocs {
		binary.Write(&out, le, uint32(at))
		binary.Write(&out, le, uint32(0)) // the section's symbol
		binary.Write(&out, le, relocType)
	}
	// The section's symbol, then an empty string table.
	out.Write([]byte{'.', 'r', 's', 'r', 'c', 0, 0, 0})
	binary.Write(&out, le, uint32(0))
	binary.Write(&out, le, int16(1))
	binary.Write(&out, le, uint16(0))
	out.Write([]byte{3, 0}) // IMAGE_SYM_CLASS_STATIC, no aux symbols
	binary.Write(&out, le, uint32(4))
	return out.Bytes(), nil
}

// versionInfo is a VS_VERSIONINFO with no version numbers (bwf's version
// is in the MSI and in "bwf-tray --version") and the given strings, in
// US English, Unicode.
func versionInfo(strs [][2]string) []byte {
	var table [][]byte
	for _, s := range strs {
		v := utf16z(s[1])
		table = append(table, block(s[0], v, uint16(len(v)/2), 1, nil))
	}
	fixed := new(bytes.Buffer)
	binary.Write(fixed, binary.LittleEndian, [13]uint32{0xfeef04bd, 0x00010000, 0, 0, 0, 0, 0x3f, 0, 0x00040004, 1, 0, 0, 0})
	sfi := block("StringFileInfo", nil, 0, 1, [][]byte{block("040904B0", nil, 0, 1, table)})
	vfi := block("VarFileInfo", nil, 0, 1, [][]byte{block("Translation", []byte{0x09, 0x04, 0xb0, 0x04}, 4, 0, nil)})
	return block("VS_VERSION_INFO", fixed.Bytes(), uint16(fixed.Len()), 0, [][]byte{sfi, vfi})
}

// block is one version resource block: length, value length, type, key,
// padding, value, padding, children (each on a 4-byte boundary).
func block(key string, value []byte, valueLen, typ uint16, children [][]byte) []byte {
	var b bytes.Buffer
	b.Write(make([]byte, 6))
	b.Write(utf16z(key))
	pad := func() {
		for b.Len()%4 != 0 {
			b.WriteByte(0)
		}
	}
	pad()
	b.Write(value)
	for _, c := range children {
		pad()
		b.Write(c)
	}
	out := b.Bytes()
	binary.LittleEndian.PutUint16(out[0:], uint16(len(out)))
	binary.LittleEndian.PutUint16(out[2:], valueLen)
	binary.LittleEndian.PutUint16(out[4:], typ)
	return out
}

func utf16z(s string) []byte {
	u := append(utf16.Encode([]rune(s)), 0)
	b := make([]byte, 2*len(u))
	for i, c := range u {
		binary.LittleEndian.PutUint16(b[2*i:], c)
	}
	return b
}

// TrayIconSizes are the frames of bwf-tray.exe's icon.
var TrayIconSizes = []int{16, 24, 32, 48, 64, 256}

// TrayWindowsResource is bwf-tray.exe's resource object for machine:
// okSVG (internal/tray/icons/ok.svg, bwf's icon on Linux too) and its
// version strings. cmd/bwf-tray's committed .syso files are its output.
func TrayWindowsResource(machine uint16, okSVG []byte) ([]byte, error) {
	d, err := Parse(okSVG)
	if err != nil {
		return nil, err
	}
	var frames []*image.NRGBA
	for _, s := range TrayIconSizes {
		frames = append(frames, Render(d, s))
	}
	return WindowsResource(machine, frames, [][2]string{
		{"FileDescription", "Backup With Friends"},
		{"ProductName", "Backup With Friends"},
		{"InternalName", "bwf-tray"},
		{"OriginalFilename", "bwf-tray.exe"},
	})
}
