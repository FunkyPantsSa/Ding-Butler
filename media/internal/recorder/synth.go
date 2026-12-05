package recorder

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"time"
)

// RenderSyntheticFrame draws a 640x360 JPEG frame showing a simulated living room,
// moving person/pet silhouette, timestamp, and stream label for mock/placeholder mode.
func RenderSyntheticFrame(streamID string, now time.Time, panOffset, tiltOffset float64) ([]byte, error) {
	const w, h = 640, 360
	img := image.NewRGBA(image.Rect(0, 0, w, h))

	// Dark slate room background with subtle grid
	bg := color.RGBA{22, 28, 38, 255}
	gridCol := color.RGBA{34, 44, 58, 255}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if x%40 == 0 || y%40 == 0 {
				img.SetRGBA(x, y, gridCol)
			} else {
				img.SetRGBA(x, y, bg)
			}
		}
	}

	// Draw room floor & sofa zone hint
	fillRect(img, 0, 230, w, h, color.RGBA{30, 39, 52, 255})
	drawRectOutline(img, 40, 170, 210, 265, color.RGBA{56, 189, 248, 200}) // rest_zone
	drawRectOutline(img, 440, 150, 600, 290, color.RGBA{248, 113, 113, 200}) // danger/forbidden zone

	// Moving simulated person silhouette
	t := float64(now.UnixNano()) / 1e9
	px := int(320 + math.Sin(t*0.7)*140 - panOffset*80)
	py := int(210 + math.Cos(t*0.5)*25 + tiltOffset*50)
	if px < 40 {
		px = 40
	}
	if px > w-40 {
		px = w - 40
	}
	// Head + torso + bbox
	fillCircle(img, px, py-36, 14, color.RGBA{125, 211, 252, 255})
	fillRect(img, px-16, py-20, px+16, py+32, color.RGBA{56, 189, 248, 255})
	drawRectOutline(img, px-26, py-54, px+26, py+42, color.RGBA{34, 197, 94, 255})

	// Moving simulated pet
	petX := int(260 + math.Cos(t*1.1)*120)
	petY := 295
	fillCircle(img, petX, petY, 10, color.RGBA{251, 191, 36, 255})
	drawRectOutline(img, petX-16, petY-14, petX+16, petY+14, color.RGBA{251, 191, 36, 255})

	// Top status bar + bitmap text
	fillRect(img, 0, 0, w, 30, color.RGBA{15, 23, 42, 230})
	label := fmt.Sprintf("CAM:%s  %s  MOCK", streamID, now.Format("15:04:05"))
	drawText(img, 12, 10, label, color.RGBA{226, 232, 240, 255})

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 78}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func fillRect(img *image.RGBA, x1, y1, x2, y2 int, c color.RGBA) {
	b := img.Bounds()
	for y := maxInt(y1, b.Min.Y); y < minInt(y2, b.Max.Y); y++ {
		for x := maxInt(x1, b.Min.X); x < minInt(x2, b.Max.X); x++ {
			img.SetRGBA(x, y, c)
		}
	}
}

func drawRectOutline(img *image.RGBA, x1, y1, x2, y2 int, c color.RGBA) {
	b := img.Bounds()
	for x := maxInt(x1, b.Min.X); x <= minInt(x2, b.Max.X-1); x++ {
		if y1 >= b.Min.Y && y1 < b.Max.Y {
			img.SetRGBA(x, y1, c)
		}
		if y2 >= b.Min.Y && y2 < b.Max.Y {
			img.SetRGBA(x, y2, c)
		}
	}
	for y := maxInt(y1, b.Min.Y); y <= minInt(y2, b.Max.Y-1); y++ {
		if x1 >= b.Min.X && x1 < b.Max.X {
			img.SetRGBA(x1, y, c)
		}
		if x2 >= b.Min.X && x2 < b.Max.X {
			img.SetRGBA(x2, y, c)
		}
	}
}

func fillCircle(img *image.RGBA, cx, cy, r int, c color.RGBA) {
	b := img.Bounds()
	for dy := -r; dy <= r; dy++ {
		for dx := -r; dx <= r; dx++ {
			if dx*dx+dy*dy <= r*r {
				x, y := cx+dx, cy+dy
				if x >= b.Min.X && x < b.Max.X && y >= b.Min.Y && y < b.Max.Y {
					img.SetRGBA(x, y, c)
				}
			}
		}
	}
}

// Tiny 3x5 bitmap font for status text overlay
var miniFont = map[rune][5]string{
	'0': {"111", "101", "101", "101", "111"},
	'1': {"010", "110", "010", "010", "111"},
	'2': {"111", "001", "111", "100", "111"},
	'3': {"111", "001", "111", "001", "111"},
	'4': {"101", "101", "111", "001", "001"},
	'5': {"111", "100", "111", "001", "111"},
	'6': {"111", "100", "111", "101", "111"},
	'7': {"111", "001", "001", "001", "001"},
	'8': {"111", "101", "111", "101", "111"},
	'9': {"111", "101", "111", "001", "111"},
	':': {"000", "010", "000", "010", "000"},
	'-': {"000", "000", "111", "000", "000"},
	'_': {"000", "000", "000", "000", "111"},
	' ': {"000", "000", "000", "000", "000"},
	'A': {"010", "101", "111", "101", "101"},
	'C': {"111", "100", "100", "100", "111"},
	'K': {"101", "101", "110", "101", "101"},
	'M': {"101", "111", "111", "101", "101"},
	'O': {"111", "101", "101", "101", "111"},
}

func drawText(img *image.RGBA, x, y int, text string, c color.RGBA) {
	cx := x
	for _, r := range text {
		if r >= 'a' && r <= 'z' {
			r = r - 'a' + 'A'
		}
		glyph, ok := miniFont[r]
		if !ok {
			glyph = miniFont['-']
		}
		for row := 0; row < 5; row++ {
			for col := 0; col < 3; col++ {
				if glyph[row][col] == '1' {
					fillRect(img, cx+col*2, y+row*2, cx+col*2+2, y+row*2+2, c)
				}
			}
		}
		cx += 8
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
