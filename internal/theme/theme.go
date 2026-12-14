// Package theme ports the canvas-colour half of renderer/theme.js.

package theme

import (
	"fmt"
	"math"
	"strings"
)

// Default is the shipped Chroma Botanical Pulse (emerald) accent, whose
// palette theme.js keeps literal. First visit applies it.
const Default = "#79da9f"

// DefaultCanvas is the emerald palette's --canvas (surface-container-lowest).
const DefaultCanvas = "#0a0f0c"

// PresetCanvas maps each Chroma preset accent to its exact dark canvas.
var PresetCanvas = map[string]string{
	"#c9bfff": "#0e0d12",
	"#ffb596": "#140c09",
	"#79da9f": "#0a0f0c",
	"#ffb0ce": "#140c0e",
}

// NormHex accepts 'abc', '#abc' or '#aabbcc' and returns '#aabbcc' or "".
func NormHex(input string) string {
	s := strings.ToLower(strings.TrimSpace(input))
	if s == "" {
		return ""
	}
	if s[0] != '#' {
		s = "#" + s
	}
	if len(s) == 4 {
		var b strings.Builder
		b.WriteByte('#')
		for i := 1; i < 4; i++ {
			b.WriteByte(s[i])
			b.WriteByte(s[i])
		}
		s = b.String()
	}
	if len(s) != 7 {
		return ""
	}
	for i := 1; i < 7; i++ {
		if !isHex(s[i]) {
			return ""
		}
	}
	return s
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
}

func hexByte(s string) int {
	v := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			v = v*16 + int(c-'0')
		case c >= 'a' && c <= 'f':
			v = v*16 + int(c-'a') + 10
		}
	}
	return v
}

func clampF(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// rgbToHsl returns hue (0-360), saturation (0-100) and lightness (0-100).
func rgbToHsl(r, g, b float64) (float64, float64, float64) {
	rr, gg, bb := r/255, g/255, b/255
	max := math.Max(rr, math.Max(gg, bb))
	min := math.Min(rr, math.Min(gg, bb))
	l := (max + min) / 2
	var h, s float64
	if max != min {
		d := max - min
		if l > 0.5 {
			s = d / (2 - max - min)
		} else {
			s = d / (max + min)
		}
		switch max {
		case rr:
			h = (gg - bb) / d
			if gg < bb {
				h += 6
			}
		case gg:
			h = (bb-rr)/d + 2
		default:
			h = (rr-gg)/d + 4
		}
		h *= 60
	}
	return h, s * 100, l * 100
}

// hslToRgb returns 0-255 components for an h/s/l triple.
func hslToRgb(h, s, l float64) (float64, float64, float64) {
	hh := math.Mod(math.Mod(h, 360)+360, 360)
	ss := clampF(s, 0, 100) / 100
	ll := clampF(l, 0, 100) / 100
	c := (1 - math.Abs(2*ll-1)) * ss
	x := c * (1 - math.Abs(math.Mod(hh/60, 2)-1))
	m := ll - c/2
	var r, g, b float64
	switch {
	case hh < 60:
		r, g, b = c, x, 0
	case hh < 120:
		r, g, b = x, c, 0
	case hh < 180:
		r, g, b = 0, c, x
	case hh < 240:
		r, g, b = 0, x, c
	case hh < 300:
		r, g, b = x, 0, c
	default:
		r, g, b = c, 0, x
	}
	return (r + m) * 255, (g + m) * 255, (b + m) * 255
}

func hexOf(r, g, b float64) string {
	to := func(v float64) int {
		return int(clampF(math.Round(v), 0, 255))
	}
	return fmt.Sprintf("#%02x%02x%02x", to(r), to(g), to(b))
}

func hslHex(h, s, l float64) string {
	r, g, b := hslToRgb(h, s, l)
	return hexOf(r, g, b)
}

// CanvasColor is theme.palette(normHex(input) || DEFAULT)['--canvas'].
func CanvasColor(input string) string {
	hex := NormHex(input)
	if hex == "" {
		hex = Default
	}
	if hex == Default {
		return DefaultCanvas
	}
	if canvas, ok := PresetCanvas[hex]; ok {
		return canvas
	}
	r := float64(hexByte(hex[1:3]))
	g := float64(hexByte(hex[3:5]))
	b := float64(hexByte(hex[5:7]))
	h, sat, _ := rgbToHsl(r, g, b)

	achromatic := sat < 10
	hue := h
	if achromatic {
		hue = 205
	}
	surfaceSat := 8.0
	if !achromatic {
		surfaceSat = clampF(sat*0.34, 6, 26)
	}
	return hslHex(hue, surfaceSat+2, 5)
}

// RGB splits a normalised '#rrggbb' into components; a bad value falls back to
// the default canvas colour so a window is never painted with a zero RGBA.
func RGB(hex string) (uint8, uint8, uint8) {
	h := NormHex(hex)
	if h == "" {
		h = DefaultCanvas
	}
	return uint8(hexByte(h[1:3])), uint8(hexByte(h[3:5])), uint8(hexByte(h[5:7]))
}
