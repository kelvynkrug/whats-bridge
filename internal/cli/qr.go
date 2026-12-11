package cli

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/png"
	"math"
	"strings"
)

// qrModules decodes a QR code PNG data URL (as GET /session returns it) back into its
// module matrix, quiet zone included. true is a dark module.
func qrModules(dataURL string) ([][]bool, error) {
	_, b64, ok := strings.Cut(dataURL, ",")
	if !ok || !strings.HasPrefix(dataURL, "data:image/png;base64") {
		return nil, errors.New("not a PNG data URL")
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, err
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	return sampleModules(img)
}

func isDark(img image.Image, x, y int) bool {
	r, g, b, _ := img.At(x, y).RGBA()
	return (r+g+b)/3 < 0x8000
}

// sampleModules finds the module size from the top-left finder pattern, which is 7
// modules wide, snaps the symbol to a valid QR size and samples each module center.
func sampleModules(img image.Image) ([][]bool, error) {
	bounds := img.Bounds()
	width := bounds.Dx()
	if width == 0 || width != bounds.Dy() {
		return nil, errors.New("QR image must be square")
	}
	x0, y0 := -1, -1
	for y := bounds.Min.Y; y < bounds.Max.Y && x0 < 0; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if isDark(img, x, y) {
				x0, y0 = x, y
				break
			}
		}
	}
	if x0 < 0 {
		return nil, errors.New("no QR code in the image")
	}
	run := 0
	for x := x0; x < bounds.Max.X && isDark(img, x, y0); x++ {
		run++
	}
	moduleSize := float64(run) / 7
	if moduleSize <= 0 {
		return nil, errors.New("no finder pattern in the image")
	}
	// The symbol is 21+4v modules plus a quiet zone of 4 on each side.
	total := float64(width) / moduleSize
	v := math.Round((total - 29) / 4)
	if v < 0 {
		v = 0
	}
	size := int(29 + 4*v)
	step := float64(width) / float64(size)
	out := make([][]bool, size)
	for my := range size {
		row := make([]bool, size)
		py := bounds.Min.Y + int((float64(my)+0.5)*step)
		for mx := range size {
			px := bounds.Min.X + int((float64(mx)+0.5)*step)
			row[mx] = isDark(img, px, py)
		}
		out[my] = row
	}
	return out, nil
}

// renderQR draws the modules with half blocks, two rows per line, light modules as
// blocks so the code reads on a dark terminal (the same convention as go-qrcode's
// ToSmallString(false)).
func renderQR(bits [][]bool) string {
	var b strings.Builder
	for y := 0; y < len(bits); y += 2 {
		for x := range bits[y] {
			top := !bits[y][x]
			bottom := false
			if y+1 < len(bits) {
				bottom = !bits[y+1][x]
			}
			switch {
			case top && bottom:
				b.WriteString("█")
			case top:
				b.WriteString("▀")
			case bottom:
				b.WriteString("▄")
			default:
				b.WriteString(" ")
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}
