package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
)

// trayIcon is the icon of the item in the menu bar: a clock face, drawn in
// black on clear as a template, which macOS colors for the menu bar. 44
// pixels, for 22 points on a Retina screen.
func trayIcon() []byte {
	const size = 44
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	c := float64(size) / 2
	// The alpha of a pixel at distance d from a line or ring of half width w.
	cover := func(d, w float64) float64 { return math.Max(0, math.Min(1, w+0.5-d)) }
	hand := func(x, y, ang, length float64) float64 {
		// distance from (x, y) to the segment from the center at ang (radians, 0 up, clockwise)
		ex, ey := c+length*math.Sin(ang), c-length*math.Cos(ang)
		dx, dy := ex-c, ey-c
		t := math.Max(0, math.Min(1, ((x-c)*dx+(y-c)*dy)/(dx*dx+dy*dy)))
		return math.Hypot(x-(c+t*dx), y-(c+t*dy))
	}
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			px, py := float64(x)+0.5, float64(y)+0.5
			a := cover(math.Abs(math.Hypot(px-c, py-c)-17), 2)
			a = math.Max(a, cover(hand(px, py, 0, 11), 1.8))
			a = math.Max(a, cover(hand(px, py, math.Pi/2, 8), 1.8))
			if a > 0 {
				img.SetNRGBA(x, y, color.NRGBA{A: uint8(a * 255)})
			}
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}
