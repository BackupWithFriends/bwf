// Package icongen renders bwf-tray's icons (contracts §26.11): a small,
// strict subset of SVG, drawn with antialiasing into an image, and an ICO
// encoder for Windows. Standard library only.
//
// Only internal/tray/icons' generator (gen.go, ignored by builds) and
// tests import it; no program links it.
//
// The subset: one <svg viewBox="0 0 W H"> holding only
//   - circle   cx cy r fill [stroke stroke-width]
//   - rect     x y width height fill
//   - polygon  points fill (nonzero fill rule)
//   - polyline points stroke stroke-width stroke-linecap="round" fill="none"
//
// with colours "#rrggbb" or "none"; no transforms, groups, text or styles.
// Anything else is an error that names the element or attribute.
package icongen

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"image"
	"image/color"
	"io"
	"math"
	"strconv"
	"strings"
)

// samples is the number of samples per pixel along each axis.
const samples = 16

// Drawing is a parsed icon: its view box and its shapes in paint order.
type Drawing struct {
	W, H   float64
	shapes []shape
}

// shape is one painted element: a coverage test and a colour.
type shape struct {
	inside func(x, y float64) bool
	col    color.NRGBA
}

// allowed attributes per element (xmlns only on svg).
var allowed = map[string]map[string]bool{
	"svg":      {"xmlns": true, "viewBox": true},
	"circle":   {"cx": true, "cy": true, "r": true, "fill": true, "stroke": true, "stroke-width": true},
	"rect":     {"x": true, "y": true, "width": true, "height": true, "fill": true},
	"polygon":  {"points": true, "fill": true},
	"polyline": {"points": true, "stroke": true, "stroke-width": true, "stroke-linecap": true, "fill": true},
}

// Parse reads an icon in the subset.
func Parse(src []byte) (*Drawing, error) {
	dec := xml.NewDecoder(bytes.NewReader(src))
	var d *Drawing
	depth := 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("icongen: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			name := t.Name.Local
			attrs, ok := allowed[name]
			if !ok {
				return nil, fmt.Errorf("icongen: element <%s> is not in the subset", name)
			}
			a := map[string]string{}
			for _, at := range t.Attr {
				k := at.Name.Local
				if at.Name.Space != "" && at.Name.Space != "xmlns" || !attrs[k] {
					return nil, fmt.Errorf("icongen: attribute %q of <%s> is not in the subset", k, name)
				}
				a[k] = at.Value
			}
			if name == "svg" {
				if depth != 1 || d != nil {
					return nil, fmt.Errorf("icongen: <svg> must be the only root")
				}
				if d, err = parseSVG(a); err != nil {
					return nil, err
				}
				continue
			}
			if depth != 2 || d == nil {
				return nil, fmt.Errorf("icongen: <%s> must be a child of <svg>", name)
			}
			s, err := parseShape(name, a)
			if err != nil {
				return nil, err
			}
			d.shapes = append(d.shapes, s...)
		case xml.EndElement:
			depth--
		case xml.CharData:
			if strings.TrimSpace(string(t)) != "" {
				return nil, fmt.Errorf("icongen: text is not in the subset")
			}
		case xml.ProcInst, xml.Comment:
		default:
			return nil, fmt.Errorf("icongen: %T is not in the subset", t)
		}
	}
	if d == nil {
		return nil, fmt.Errorf("icongen: no <svg>")
	}
	return d, nil
}

func parseSVG(a map[string]string) (*Drawing, error) {
	f := strings.Fields(a["viewBox"])
	if len(f) != 4 || f[0] != "0" || f[1] != "0" {
		return nil, fmt.Errorf("icongen: viewBox must be \"0 0 W H\"")
	}
	w, err1 := strconv.ParseFloat(f[2], 64)
	h, err2 := strconv.ParseFloat(f[3], 64)
	if err1 != nil || err2 != nil || w <= 0 || h <= 0 {
		return nil, fmt.Errorf("icongen: bad viewBox %q", a["viewBox"])
	}
	return &Drawing{W: w, H: h}, nil
}

// num reads a required number attribute.
func num(el string, a map[string]string, k string) (float64, error) {
	v, ok := a[k]
	if !ok {
		return 0, fmt.Errorf("icongen: <%s> needs %s", el, k)
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("icongen: <%s> %s=%q is not a number", el, k, v)
	}
	return f, nil
}

// paint reads a colour: "#rrggbb", or "none" (ok false).
func paint(el, k, v string) (color.NRGBA, bool, error) {
	if v == "" || v == "none" {
		return color.NRGBA{}, false, nil
	}
	if len(v) != 7 || v[0] != '#' {
		return color.NRGBA{}, false, fmt.Errorf("icongen: <%s> %s=%q is not #rrggbb or none", el, k, v)
	}
	n, err := strconv.ParseUint(v[1:], 16, 32)
	if err != nil {
		return color.NRGBA{}, false, fmt.Errorf("icongen: <%s> %s=%q is not #rrggbb or none", el, k, v)
	}
	return color.NRGBA{R: uint8(n >> 16), G: uint8(n >> 8), B: uint8(n), A: 255}, true, nil
}

// points reads "x,y x,y ...".
func points(el, v string) ([][2]float64, error) {
	var out [][2]float64
	for _, p := range strings.Fields(v) {
		xs, ys, ok := strings.Cut(p, ",")
		x, err1 := strconv.ParseFloat(xs, 64)
		y, err2 := strconv.ParseFloat(ys, 64)
		if !ok || err1 != nil || err2 != nil {
			return nil, fmt.Errorf("icongen: <%s> point %q is not x,y", el, p)
		}
		out = append(out, [2]float64{x, y})
	}
	if len(out) < 2 {
		return nil, fmt.Errorf("icongen: <%s> needs at least two points", el)
	}
	return out, nil
}

func parseShape(el string, a map[string]string) ([]shape, error) {
	fill, hasFill, err := paint(el, "fill", a["fill"])
	if err != nil {
		return nil, err
	}
	stroke, hasStroke, err := paint(el, "stroke", a["stroke"])
	if err != nil {
		return nil, err
	}
	var sw float64
	if hasStroke {
		if sw, err = num(el, a, "stroke-width"); err != nil {
			return nil, err
		}
	}
	var out []shape
	switch el {
	case "circle":
		cx, err1 := num(el, a, "cx")
		cy, err2 := num(el, a, "cy")
		r, err3 := num(el, a, "r")
		if err := firstErr(err1, err2, err3); err != nil {
			return nil, err
		}
		if hasFill {
			out = append(out, shape{func(x, y float64) bool { return dist(x-cx, y-cy) <= r }, fill})
		}
		if hasStroke {
			out = append(out, shape{func(x, y float64) bool { return math.Abs(dist(x-cx, y-cy)-r) <= sw/2 }, stroke})
		}
	case "rect":
		x0, err1 := num(el, a, "x")
		y0, err2 := num(el, a, "y")
		w, err3 := num(el, a, "width")
		h, err4 := num(el, a, "height")
		if err := firstErr(err1, err2, err3, err4); err != nil {
			return nil, err
		}
		if hasFill {
			out = append(out, shape{func(x, y float64) bool { return x >= x0 && x < x0+w && y >= y0 && y < y0+h }, fill})
		}
	case "polygon":
		pts, err := points(el, a["points"])
		if err != nil {
			return nil, err
		}
		if hasFill {
			out = append(out, shape{func(x, y float64) bool { return winding(pts, x, y) != 0 }, fill})
		}
	case "polyline":
		if hasFill {
			return nil, fmt.Errorf("icongen: <polyline> must have fill=\"none\"")
		}
		if a["stroke-linecap"] != "round" {
			return nil, fmt.Errorf("icongen: <polyline> needs stroke-linecap=\"round\"")
		}
		pts, err := points(el, a["points"])
		if err != nil {
			return nil, err
		}
		if hasStroke {
			out = append(out, shape{func(x, y float64) bool { return nearPolyline(pts, x, y, sw/2) }, stroke})
		}
	}
	return out, nil
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// winding is the winding number of the polygon around (x, y).
func winding(pts [][2]float64, x, y float64) int {
	w := 0
	for i := range pts {
		a, b := pts[i], pts[(i+1)%len(pts)]
		cross := float64((b[0]-a[0])*(y-a[1])) - float64((x-a[0])*(b[1]-a[1]))
		if a[1] <= y {
			if b[1] > y && cross > 0 {
				w++
			}
		} else if b[1] <= y && cross < 0 {
			w--
		}
	}
	return w
}

// nearPolyline: (x, y) is within half of the stroke width of a segment
// (round caps and joins).
func nearPolyline(pts [][2]float64, x, y, half float64) bool {
	for i := 0; i+1 < len(pts); i++ {
		if segDist(pts[i], pts[i+1], x, y) <= half {
			return true
		}
	}
	return false
}

func segDist(a, b [2]float64, x, y float64) float64 {
	dx, dy := b[0]-a[0], b[1]-a[1]
	t := 0.0
	if l := float64(dx*dx) + float64(dy*dy); l > 0 {
		t = math.Max(0, math.Min(1, (float64((x-a[0])*dx)+float64((y-a[1])*dy))/l))
	}
	return dist(x-(a[0]+float64(t*dx)), y-(a[1]+float64(t*dy)))
}

// dist is the length of (dx, dy), computed the same way on every
// architecture: math.Hypot is assembly on amd64 and Go elsewhere, and
// the compiler may fuse a multiply and an add into one instruction (FMA)
// on arm64 unless a conversion rounds the product. Either changed an
// edge pixel of the committed icons on an arm64 Mac.
func dist(dx, dy float64) float64 { return math.Sqrt(float64(dx*dx) + float64(dy*dy)) }

// Render draws d into a size × size image, 16 × 16 samples per pixel,
// each shape painted over the earlier ones by its coverage.
func Render(d *Drawing, size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	sx, sy := d.W/float64(size), d.H/float64(size)
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var r, g, b, a float64 // premultiplied, 0..1
			for _, s := range d.shapes {
				cov := Coverage(s.inside, float64(px)*sx, float64(py)*sy, sx, sy)
				if cov == 0 {
					continue
				}
				// Each product is rounded before the sum (no FMA; see dist).
				r = float64(float64(s.col.R)/255*cov) + float64(r*(1-cov))
				g = float64(float64(s.col.G)/255*cov) + float64(g*(1-cov))
				b = float64(float64(s.col.B)/255*cov) + float64(b*(1-cov))
				a = cov + float64(a*(1-cov))
			}
			if a > 0 {
				img.SetNRGBA(px, py, color.NRGBA{R: to8(r / a), G: to8(g / a), B: to8(b / a), A: to8(a)})
			}
		}
	}
	return img
}

// Coverage is the share of 16 × 16 samples of the cell (x, y, w, h)
// inside a shape.
func Coverage(inside func(x, y float64) bool, x, y, w, h float64) float64 {
	n := 0
	for j := 0; j < samples; j++ {
		for i := 0; i < samples; i++ {
			if inside(x+(float64(i)+0.5)*w/samples, y+(float64(j)+0.5)*h/samples) {
				n++
			}
		}
	}
	return float64(n) / (samples * samples)
}

func to8(v float64) uint8 { return uint8(math.Round(math.Max(0, math.Min(1, v)) * 255)) }
