//go:build ignore

// gen renders the SVG sources into the committed PNG and ICO files
// (contracts §26.11). Run it with: go generate ./internal/tray/icons
package main

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"os"

	"github.com/backupwithfriends/bwf/internal/tray/icongen"
)

// The generated sizes; icons_test.go checks the committed files have them.
const pngSize = 64

var icoSizes = []int{16, 24, 32, 48}

func main() {
	for _, name := range []string{"ok", "busy", "warning", "error"} {
		if err := one(name); err != nil {
			fmt.Fprintln(os.Stderr, "gen:", err)
			os.Exit(1)
		}
	}
}

func one(name string) error {
	src, err := os.ReadFile(name + ".svg")
	if err != nil {
		return err
	}
	d, err := icongen.Parse(src)
	if err != nil {
		return fmt.Errorf("%s.svg: %w", name, err)
	}
	var b bytes.Buffer
	if err := png.Encode(&b, icongen.Render(d, pngSize)); err != nil {
		return err
	}
	if err := os.WriteFile(name+".png", b.Bytes(), 0o644); err != nil {
		return err
	}
	var frames []*image.NRGBA
	for _, s := range icoSizes {
		frames = append(frames, icongen.Render(d, s))
	}
	ico, err := icongen.EncodeICO(frames)
	if err != nil {
		return err
	}
	return os.WriteFile(name+".ico", ico, 0o644)
}
