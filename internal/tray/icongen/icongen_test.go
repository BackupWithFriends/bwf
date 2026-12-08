package icongen

import (
	"image"
	"image/color"
	"math"
	"strings"
	"testing"
)

func svg(body string) []byte {
	return []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64">` + body + `</svg>`)
}

// TestRefused: anything outside the subset is an error naming it.
func TestRefused(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		{`<g/>`, "<g>"},
		{`<path d="M0 0"/>`, "<path>"},
		{`<circle cx="1" cy="1" r="1" fill="#000000" transform="scale(2)"/>`, `"transform"`},
		{`<circle cx="1" cy="1" r="1" fill="red"/>`, "#rrggbb"},
		{`<circle cx="1" cy="1" fill="#000000"/>`, "needs r"},
		{`<rect x="a" y="1" width="1" height="1" fill="#000000"/>`, "not a number"},
		{`<polygon points="1,1 2" fill="#000000"/>`, "not x,y"},
		{`<polyline points="1,1 2,2" stroke="#000000" stroke-width="1" fill="#000000" stroke-linecap="round"/>`, `fill="none"`},
		{`<polyline points="1,1 2,2" stroke="#000000" stroke-width="1" fill="none"/>`, "round"},
		{`text`, "text"},
		{`<circle cx="1" cy="1" r="1" fill="#000000"><circle cx="1" cy="1" r="1" fill="#000000"/></circle>`, "child of <svg>"},
	} {
		_, err := Parse(svg(c.src))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v (want %q)", c.src, err, c.want)
		}
	}
	for _, src := range []string{`<svg viewBox="0 0 64"/>`, `<svg viewBox="1 0 64 64"/>`, `<circle/>`, ``} {
		if _, err := Parse([]byte(src)); err == nil {
			t.Errorf("%q: no error", src)
		}
	}
}

// area is the rendered alpha summed over the image, in view-box units².
func area(t *testing.T, body string, size int) float64 {
	t.Helper()
	d, err := Parse(svg(body))
	if err != nil {
		t.Fatal(err)
	}
	img := Render(d, size)
	sum := 0.0
	for i := 3; i < len(img.Pix); i += 4 {
		sum += float64(img.Pix[i]) / 255
	}
	cell := 64.0 / float64(size)
	return sum * cell * cell
}

// TestCoverage: a circle's and a polygon's rendered area is within 1 %
// of the exact area.
func TestCoverage(t *testing.T) {
	for _, size := range []int{16, 64} {
		if got, want := area(t, `<circle cx="32" cy="32" r="28" fill="#ff0000"/>`, size), math.Pi*28*28; math.Abs(got-want)/want > 0.01 {
			t.Errorf("circle at %d px: %.1f, want %.1f", size, got, want)
		}
		// The busy arrow: a 15×16 triangle-ish head and a 10×18 shaft.
		want := 0.5*30*16 + 10*18
		if got := area(t, `<polygon points="32,14 47,30 37,30 37,48 27,48 27,30 17,30" fill="#00ff00"/>`, size); math.Abs(got-want)/want > 0.01 {
			t.Errorf("polygon at %d px: %.1f, want %.1f", size, got, want)
		}
	}
	// A rect on pixel edges is exact; a stroke is round-capped.
	if got := area(t, `<rect x="8" y="8" width="16" height="32" fill="#000000"/>`, 64); got != 16*32 {
		t.Errorf("rect: %v", got)
	}
	want := 20.0*6 + math.Pi*3*3
	if got := area(t, `<polyline points="20,32 40,32" stroke="#000000" stroke-width="6" stroke-linecap="round" fill="none"/>`, 64); math.Abs(got-want)/want > 0.01 {
		t.Errorf("stroke: %.1f, want %.1f", got, want)
	}
	// Winding: a self-overlapping star is filled in the middle (nonzero).
	if winding([][2]float64{{32, 2}, {50, 60}, {4, 22}, {60, 22}, {14, 60}}, 32, 30) == 0 {
		t.Error("nonzero rule: the star's centre is not inside")
	}
}

// TestPaintOrder: a later shape covers an earlier one.
func TestPaintOrder(t *testing.T) {
	d, err := Parse(svg(`<rect x="0" y="0" width="64" height="64" fill="#ff0000"/><rect x="0" y="0" width="32" height="64" fill="#0000ff"/>`))
	if err != nil {
		t.Fatal(err)
	}
	img := Render(d, 8)
	if c := img.NRGBAAt(1, 1); c != (color.NRGBA{0, 0, 255, 255}) {
		t.Errorf("left: %v", c)
	}
	if c := img.NRGBAAt(6, 1); c != (color.NRGBA{255, 0, 0, 255}) {
		t.Errorf("right: %v", c)
	}
}

func TestICORoundTrip(t *testing.T) {
	var frames []*image.NRGBA
	for _, s := range []int{16, 24, 256} {
		img := image.NewNRGBA(image.Rect(0, 0, s, s))
		img.SetNRGBA(1, 2, color.NRGBA{10, 20, 30, 40})
		img.SetNRGBA(s-1, s-1, color.NRGBA{200, 100, 50, 255})
		frames = append(frames, img)
	}
	b, err := EncodeICO(frames)
	if err != nil {
		t.Fatal(err)
	}
	if b[6] != 16 || b[6+32] != 0 { // 256 is written as 0
		t.Errorf("directory sizes %d %d", b[6], b[6+32])
	}
	got, err := DecodeICO(b)
	if err != nil || len(got) != 3 {
		t.Fatalf("%d %v", len(got), err)
	}
	for i := range frames {
		if string(got[i].Pix) != string(frames[i].Pix) {
			t.Errorf("frame %d differs", i)
		}
	}
	if _, err := EncodeICO([]*image.NRGBA{image.NewNRGBA(image.Rect(0, 0, 3, 4))}); err == nil {
		t.Error("a non-square image was encoded")
	}
	if _, err := DecodeICO([]byte("nope")); err == nil {
		t.Error("garbage decoded")
	}
}
