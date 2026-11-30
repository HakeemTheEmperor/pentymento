// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"

	"github.com/srwiley/oksvg"
	"github.com/srwiley/rasterx"
)

// export is one file made from an SVG master.
type export struct {
	// Source is the master, relative to the brand directory.
	Source string
	// Out is the export's path, relative to the brand directory: a .png,
	// or a .ico holding one PNG per size.
	Out string
	// Width and Height are the PNG's size; for an icon, Sizes are its
	// square sizes.
	Width, Height int
	Sizes         []int
}

// exports lists every export (Brand 14.1, 14.2).
func exports() []export {
	var out []export
	for _, v := range []string{"mark", "mark-dark", "mark-ink", "mark-white"} {
		for _, s := range []int{512, 256, 128} {
			out = append(out, export{Source: "logo/" + v + ".svg", Out: fmt.Sprintf("png/%s-%d.png", v, s), Width: s, Height: s})
		}
	}
	for _, v := range []string{"mark-small", "mark-small-dark", "mark-small-ink"} {
		for _, s := range []int{64, 32, 16} {
			out = append(out, export{Source: "logo/" + v + ".svg", Out: fmt.Sprintf("png/%s-%d.png", v, s), Width: s, Height: s})
		}
	}
	for _, v := range []string{"lockup", "lockup-dark", "lockup-ink"} {
		out = append(out, export{Source: "logo/" + v + ".svg", Out: "png/" + v + ".png", Height: 128})
	}
	out = append(out,
		export{Source: "logo/mark-small.svg", Out: "web/favicon.ico", Sizes: []int{16, 32}},
		export{Source: "web/apple-touch-icon.svg", Out: "web/apple-touch-icon.png", Width: 180, Height: 180},
		export{Source: "web/social-preview.svg", Out: "web/social-preview.png", Width: 1280, Height: 640},
		export{Source: "web/social-preview-dark.svg", Out: "web/social-preview-dark.png", Width: 1280, Height: 640},
		export{Source: "web/banner.svg", Out: "web/banner.png", Width: 1280, Height: 320},
		export{Source: "web/banner-dark.svg", Out: "web/banner-dark.png", Width: 1280, Height: 320},
	)
	return out
}

// render rasterizes an SVG master at a size; a zero width keeps the
// master's aspect ratio at the given height.
func render(svg []byte, w, h int) (*image.RGBA, error) {
	icon, err := oksvg.ReadIconStream(bytes.NewReader(svg), oksvg.IgnoreErrorMode)
	if err != nil {
		return nil, err
	}
	if w == 0 {
		w = int(icon.ViewBox.W*float64(h)/icon.ViewBox.H + 0.5)
	}
	icon.SetTarget(0, 0, float64(w), float64(h))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	scanner := rasterx.NewScannerGV(w, h, img, img.Bounds())
	icon.Draw(rasterx.NewDasher(w, h, scanner), 1)
	return img, nil
}

// build makes an export's bytes from its master.
func build(dir string, e export) ([]byte, error) {
	svg, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(e.Source))) // #nosec G304 -- the brand directory's masters
	if err != nil {
		return nil, err
	}
	if len(e.Sizes) == 0 {
		img, err := render(svg, e.Width, e.Height)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Source, err)
		}
		return encodePNG(img)
	}
	var frames [][]byte
	for _, s := range e.Sizes {
		img, err := render(svg, s, s)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Source, err)
		}
		b, err := encodePNG(img)
		if err != nil {
			return nil, err
		}
		frames = append(frames, b)
	}
	return encodeICO(e.Sizes, frames), nil
}

func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// encodeICO writes an icon file holding one PNG per size, which every
// current browser and Windows reads.
func encodeICO(sizes []int, frames [][]byte) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, [3]uint16{0, 1, uint16(len(frames))}) // #nosec G115 -- a few frames
	offset := 6 + 16*len(frames)
	for i, f := range frames {
		s := byte(sizes[i] % 256) // #nosec G115 -- 256 is written as 0, as the format says
		_ = binary.Write(&buf, binary.LittleEndian, struct {
			W, H, Colours, Reserved byte
			Planes, BPP             uint16
			Size, Offset            uint32
		}{s, s, 0, 0, 1, 32, uint32(len(f)), uint32(offset)}) // #nosec G115 -- small files
		offset += len(f)
	}
	for _, f := range frames {
		buf.Write(f)
	}
	return buf.Bytes()
}

// decodeICO returns the images of an icon file of PNG frames.
func decodeICO(b []byte) ([]image.Image, error) {
	r := bytes.NewReader(b)
	var head [3]uint16
	if err := binary.Read(r, binary.LittleEndian, &head); err != nil || head[1] != 1 {
		return nil, errors.New("not an icon file")
	}
	var out []image.Image
	for i := range int(head[2]) {
		var e struct {
			W, H, Colours, Reserved byte
			Planes, BPP             uint16
			Size, Offset            uint32
		}
		if _, err := r.Seek(int64(6+16*i), io.SeekStart); err != nil {
			return nil, err
		}
		if err := binary.Read(r, binary.LittleEndian, &e); err != nil {
			return nil, err
		}
		end := int(e.Offset) + int(e.Size)
		if end > len(b) {
			return nil, errors.New("icon frame past the end of the file")
		}
		img, err := png.Decode(bytes.NewReader(b[e.Offset:end]))
		if err != nil {
			return nil, err
		}
		out = append(out, img)
	}
	return out, nil
}

// images decodes an export's bytes: one image, or an icon's frames.
func images(name string, b []byte) ([]image.Image, error) {
	if filepath.Ext(name) == ".ico" {
		return decodeICO(b)
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return []image.Image{img}, nil
}

// pixelTolerance is how far a committed export's channel may differ from a
// fresh render: rasterizing in floating point can differ by a step
// between CPUs.
const pixelTolerance = 3

// same reports whether two exports show the same pixels, within
// pixelTolerance.
func same(name string, a, b []byte) (bool, error) {
	ia, err := images(name, a)
	if err != nil {
		return false, err
	}
	ib, err := images(name, b)
	if err != nil {
		return false, err
	}
	if len(ia) != len(ib) {
		return false, nil
	}
	for i := range ia {
		if ia[i].Bounds() != ib[i].Bounds() {
			return false, nil
		}
		bd := ia[i].Bounds()
		for y := bd.Min.Y; y < bd.Max.Y; y++ {
			for x := bd.Min.X; x < bd.Max.X; x++ {
				r1, g1, b1, a1 := ia[i].At(x, y).RGBA()
				r2, g2, b2, a2 := ib[i].At(x, y).RGBA()
				for _, d := range [][2]uint32{{r1, r2}, {g1, g2}, {b1, b2}, {a1, a2}} {
					diff := int(d[0]>>8) - int(d[1]>>8)
					if diff > pixelTolerance || diff < -pixelTolerance {
						return false, nil
					}
				}
			}
		}
	}
	return true, nil
}
