package icongen

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
)

// EncodeICO writes square images as one ICO file (the Windows icon
// format the tray library loads): one 32-bit BGRA DIB per image, rows
// bottom-up, with an empty AND mask (the alpha channel is the mask).
// Sizes must be 1 to 256 pixels.
func EncodeICO(imgs []*image.NRGBA) ([]byte, error) {
	var head, body bytes.Buffer
	le := binary.LittleEndian
	binary.Write(&head, le, [3]uint16{0, 1, uint16(len(imgs))}) // reserved, type icon, count
	offset := 6 + 16*len(imgs)
	for _, img := range imgs {
		w, h := img.Rect.Dx(), img.Rect.Dy()
		if w != h || w < 1 || w > 256 {
			return nil, errors.New("icongen: ICO images must be square, 1 to 256 pixels")
		}
		maskRow := (w + 31) / 32 * 4
		dib := new(bytes.Buffer)
		binary.Write(dib, le, struct {
			Size                   uint32
			Width, Height          int32
			Planes, BitCount       uint16
			Compression, SizeImage uint32
			XPels, YPels           int32
			ClrUsed, ClrImportant  uint32
		}{40, int32(w), int32(2 * h), 1, 32, 0, uint32(w*h*4 + maskRow*h), 0, 0, 0, 0})
		for y := h - 1; y >= 0; y-- {
			for x := 0; x < w; x++ {
				c := img.NRGBAAt(img.Rect.Min.X+x, img.Rect.Min.Y+y)
				dib.Write([]byte{c.B, c.G, c.R, c.A})
			}
		}
		dib.Write(make([]byte, maskRow*h))
		dim := byte(w)
		if w == 256 {
			dim = 0
		}
		head.Write([]byte{dim, dim, 0, 0})
		binary.Write(&head, le, [2]uint16{1, 32})
		binary.Write(&head, le, [2]uint32{uint32(dib.Len()), uint32(offset)})
		offset += dib.Len()
		body.Write(dib.Bytes())
	}
	return append(head.Bytes(), body.Bytes()...), nil
}

// DecodeICO reads what EncodeICO writes (32-bit DIB frames only), for
// tests.
func DecodeICO(b []byte) ([]*image.NRGBA, error) {
	le := binary.LittleEndian
	if len(b) < 6 || le.Uint16(b[2:]) != 1 {
		return nil, errors.New("icongen: not an icon file")
	}
	n := int(le.Uint16(b[4:]))
	var out []*image.NRGBA
	for i := 0; i < n; i++ {
		e := 6 + 16*i
		if len(b) < e+16 {
			return nil, errors.New("icongen: short icon directory")
		}
		size, off := int(le.Uint32(b[e+8:])), int(le.Uint32(b[e+12:]))
		if off+size > len(b) || size < 40 {
			return nil, errors.New("icongen: frame outside the file")
		}
		d := b[off : off+size]
		w, h2, bits := int(int32(le.Uint32(d[4:]))), int(int32(le.Uint32(d[8:]))), le.Uint16(d[14:])
		h := h2 / 2
		if bits != 32 || w <= 0 || h <= 0 || 40+w*h*4 > len(d) {
			return nil, errors.New("icongen: unsupported frame")
		}
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		p := 40
		for y := h - 1; y >= 0; y-- {
			for x := 0; x < w; x++ {
				img.SetNRGBA(x, y, color.NRGBA{B: d[p], G: d[p+1], R: d[p+2], A: d[p+3]})
				p += 4
			}
		}
		out = append(out, img)
	}
	return out, nil
}
