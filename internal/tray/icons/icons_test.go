package icons

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"testing"

	"github.com/backupwithfriends/bwf/internal/tray/icongen"
)

// same compares decoded pixels, so that another zlib does not matter.
func same(t *testing.T, what string, got image.Image, want *image.NRGBA) {
	t.Helper()
	if got.Bounds() != want.Bounds() {
		t.Fatalf("%s: size %v, want %v", what, got.Bounds(), want.Bounds())
	}
	for y := want.Rect.Min.Y; y < want.Rect.Max.Y; y++ {
		for x := want.Rect.Min.X; x < want.Rect.Max.X; x++ {
			r1, g1, b1, a1 := got.At(x, y).RGBA()
			r2, g2, b2, a2 := want.At(x, y).RGBA()
			if r1 != r2 || g1 != g2 || b1 != b2 || a1 != a2 {
				t.Fatalf("%s: pixel %d,%d differs: run go generate ./internal/tray/icons", what, x, y)
			}
		}
	}
}

// TestCommittedIcons: the committed PNG and ICO files are what the SVGs
// render to (contracts §26.11), and the ICOs have the four frames.
func TestCommittedIcons(t *testing.T) {
	for _, s := range States {
		src, err := os.ReadFile(s.String() + ".svg")
		if err != nil {
			t.Fatal(err)
		}
		d, err := icongen.Parse(src)
		if err != nil {
			t.Fatalf("%s.svg: %v", s, err)
		}
		img, err := png.Decode(bytes.NewReader(PNG(s)))
		if err != nil {
			t.Fatalf("%s.png: %v", s, err)
		}
		same(t, s.String()+".png", img, icongen.Render(d, 64))
		frames, err := icongen.DecodeICO(ICO(s))
		if err != nil || len(frames) != 4 {
			t.Fatalf("%s.ico: %d frames, %v", s, len(frames), err)
		}
		for i, size := range []int{16, 24, 32, 48} {
			same(t, s.String()+".ico", frames[i], icongen.Render(d, size))
		}
	}
	if !bytes.Equal(PNG(State(9)), PNG(Error)) || !bytes.Equal(ICO(State(9)), ICO(Error)) || State(9).String() != "unknown" {
		t.Error("an unknown state is not the error icon")
	}
	// The states differ.
	for i, a := range States {
		for _, b := range States[i+1:] {
			if bytes.Equal(PNG(a), PNG(b)) || bytes.Equal(ICO(a), ICO(b)) {
				t.Errorf("%s and %s share an icon", a, b)
			}
		}
	}
}
