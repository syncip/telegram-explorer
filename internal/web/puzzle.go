package web

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/gif"
	"math/rand/v2"

	crand "crypto/rand"
)

const (
	puzzleDigits = 4
	puzzleScale  = 5 // cells per dot of a digit
	puzzleWidth  = 136
	puzzleHeight = 50
	puzzleFrames = 48
	puzzleDelay  = 5 // hundredths of a second
	// puzzleNoise is the share of cells that change at random in each picture.
	puzzleNoise = 0.05
)

// digitDots are the digits as 5x7 dots, one byte per row.
var digitDots = [10][7]byte{
	{0b01110, 0b10001, 0b10001, 0b10001, 0b10001, 0b10001, 0b01110},
	{0b00100, 0b01100, 0b00100, 0b00100, 0b00100, 0b00100, 0b01110},
	{0b01110, 0b10001, 0b00001, 0b00110, 0b01000, 0b10000, 0b11111},
	{0b11110, 0b00001, 0b00001, 0b01110, 0b00001, 0b00001, 0b11110},
	{0b10010, 0b10010, 0b10010, 0b11111, 0b00010, 0b00010, 0b00010},
	{0b11111, 0b10000, 0b11110, 0b00001, 0b00001, 0b10001, 0b01110},
	{0b01110, 0b10000, 0b10000, 0b11110, 0b10001, 0b10001, 0b01110},
	{0b11111, 0b00001, 0b00010, 0b00100, 0b00100, 0b01000, 0b01000},
	{0b01110, 0b10001, 0b10001, 0b01110, 0b10001, 0b10001, 0b01110},
	{0b01110, 0b10001, 0b10001, 0b01111, 0b00001, 0b00001, 0b01110},
}

// newPuzzle returns digits and an animation in which only the movement shows
// them: random dots drift one way, and the opposite way inside of the digits.
func newPuzzle() (answer, picture string, err error) {
	var seed [32]byte
	crand.Read(seed[:])
	rnd := rand.New(rand.NewChaCha8(seed))

	inside := make([]bool, puzzleWidth*puzzleHeight)
	free := puzzleWidth - puzzleDigits*5*puzzleScale
	x := 0
	for range puzzleDigits {
		d := rnd.IntN(10)
		answer += string(rune('0' + d))
		// Uneven gaps, but always one between two digits.
		gap := free / (puzzleDigits + 1)
		x += gap - 2 + rnd.IntN(4)
		y := rnd.IntN(puzzleHeight - 7*puzzleScale - 4)
		for row, dots := range digitDots[d] {
			for col := range 5 {
				if dots>>(4-col)&1 == 0 {
					continue
				}
				for dy := range puzzleScale {
					for dx := range puzzleScale {
						inside[(y+2+row*puzzleScale+dy)*puzzleWidth+x+col*puzzleScale+dx] = true
					}
				}
			}
		}
		x += 5 * puzzleScale
	}

	dirs := [][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}, {1, 1}, {-1, 1}}
	dir := dirs[rnd.IntN(len(dirs))]
	// The fields are larger than the picture by the way the dots travel, so
	// nothing repeats.
	const fw, fh = puzzleWidth + 2*puzzleFrames, puzzleHeight + 2*puzzleFrames
	fields := [2][]bool{make([]bool, fw*fh), make([]bool, fw*fh)}
	for _, f := range fields {
		for i := range f {
			f[i] = rnd.Uint32()&1 == 1
		}
	}
	// Grey tones instead of black and white: large flickering contrasts are hard
	// to look at.
	palette := color.Palette{color.Gray{52}, color.Gray{206}}
	anim := gif.GIF{}
	for f := range puzzleFrames {
		img := image.NewPaletted(image.Rect(0, 0, puzzleWidth, puzzleHeight), palette)
		for y := range puzzleHeight {
			for x := range puzzleWidth {
				at := y*puzzleWidth + x
				field, sign := fields[0], 1
				if inside[at] {
					field, sign = fields[1], -1
				}
				on := field[(y+puzzleFrames+sign*dir[1]*f)*fw+x+puzzleFrames+sign*dir[0]*f]
				if rnd.Float32() < puzzleNoise {
					on = rnd.Uint32()&1 == 1
				}
				if on {
					img.Pix[at] = 1
				}
			}
		}
		anim.Image = append(anim.Image, img)
		anim.Delay = append(anim.Delay, puzzleDelay)
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &anim); err != nil {
		return "", "", err
	}
	return answer, "data:image/gif;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}
