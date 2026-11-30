// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"encoding/json"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var brandDir = filepath.Join("..", "..", "..", "docs", "brand")

// TestRenderMark: the mark renders with its layers in the deep shade at
// the centre and nothing in the corners.
func TestRenderMark(t *testing.T) {
	svg, err := os.ReadFile(filepath.Join(brandDir, "logo", "mark.svg")) // #nosec G304 -- the repository's brand kit
	if err != nil {
		t.Fatal(err)
	}
	img, err := render(svg, 64, 64)
	if err != nil {
		t.Fatal(err)
	}
	if c := img.RGBAAt(32, 32); c != (color.RGBA{0x37, 0x30, 0xA3, 0xFF}) {
		t.Errorf("centre = %v, want the deep shade #3730A3", c)
	}
	if c := img.RGBAAt(1, 1); c.A != 0 {
		t.Errorf("corner = %v, want transparent", c)
	}
}

func TestICO(t *testing.T) {
	b, err := build(brandDir, export{Source: "logo/mark-small.svg", Out: "favicon.ico", Sizes: []int{16, 32}})
	if err != nil {
		t.Fatal(err)
	}
	imgs, err := decodeICO(b)
	if err != nil || len(imgs) != 2 || imgs[0].Bounds().Dx() != 16 || imgs[1].Bounds().Dx() != 32 {
		t.Fatalf("frames %d, %v", len(imgs), err)
	}
	if ok, err := same("favicon.ico", b, b); !ok || err != nil {
		t.Errorf("an icon differs from itself: %v", err)
	}
}

// TestExportsCurrent: every committed export matches its master, as
// make lint checks.
func TestExportsCurrent(t *testing.T) {
	if err := run(brandDir, true); err != nil {
		t.Fatal(err)
	}
}

// palette reads Brand 7's colour table: role → light and dark hex.
func palette(t *testing.T) map[string][2]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "design", "pentymento-brand.md"))
	if err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile("^\\| ([A-Za-z, ]+) \\| `(#[0-9A-F]{6})` \\| `(#[0-9A-F]{6})` \\|")
	out := map[string][2]string{}
	for _, line := range strings.Split(string(b), "\n") {
		if m := row.FindStringSubmatch(strings.TrimRight(line, "\r")); m != nil {
			out[m[1]] = [2]string{m[2], m[3]}
		}
	}
	if len(out) != 8 {
		t.Fatalf("Brand 7 has %d colours, want 8: %v", len(out), out)
	}
	return out
}

func luminance(hex string) float64 {
	var c [3]float64
	for i := range 3 {
		v, _ := strconv.ParseUint(hex[1+2*i:3+2*i], 16, 8)
		x := float64(v) / 255
		if x <= 0.03928 {
			c[i] = x / 12.92
		} else {
			c[i] = math.Pow((x+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*c[0] + 0.7152*c[1] + 0.0722*c[2]
}

func contrast(a, b string) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// TestPaletteContrast (Brand 7.1): every colour of the palette passes WCAG
// AA, 4.5:1, against the surface of its mode.
func TestPaletteContrast(t *testing.T) {
	p := palette(t)
	surface := p["Surface"]
	for role, c := range p {
		if role == "Surface" {
			continue
		}
		for mode := range 2 {
			if r := contrast(c[mode], surface[mode]); r < 4.5 {
				t.Errorf("%s %s on %s: %.2f:1, below 4.5:1", role, c[mode], surface[mode], r)
			}
		}
	}
}

// TestTerminalTheme (Brand 9.2): the screenshot theme uses the dark
// surface and ink, the indigo for the cursor, and the dark status colours.
func TestTerminalTheme(t *testing.T) {
	p := palette(t)
	b, err := os.ReadFile(filepath.Join(brandDir, "terminal", "pentymento-dark.json")) // #nosec G304 -- the repository's brand kit
	if err != nil {
		t.Fatal(err)
	}
	var theme map[string]string
	if err := json.Unmarshal(b, &theme); err != nil {
		t.Fatal(err)
	}
	for key, role := range map[string]string{"background": "Surface", "foreground": "Ink", "cursor": "Brand", "green": "OK", "yellow": "Warning", "red": "Critical"} {
		if theme[key] != p[role][1] {
			t.Errorf("%s = %s, want %s's dark value %s", key, theme[key], role, p[role][1])
		}
	}
}
