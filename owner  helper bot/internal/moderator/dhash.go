package moderator

import (
	"bytes"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math/bits"
)

// ComputeDHash calculates a 64-bit perceptual difference hash (dHash) for JPEG/PNG/GIF bytes.
// Two visually similar images (even resized or recompressed) have a small Hamming distance.
func ComputeDHash(imgBytes []byte) (uint64, bool) {
	img, _, err := image.Decode(bytes.NewReader(imgBytes))
	if err != nil {
		return 0, false
	}
	return computeDHashImage(img), true
}

func computeDHashImage(img image.Image) uint64 {
	b := img.Bounds()
	w := b.Dx()
	h := b.Dy()
	if w <= 0 || h <= 0 {
		return 0
	}

	// Sample a 9x8 grayscale grid directly from source bounds (no extra dependency needed).
	var grid [8][9]uint32
	for y := 0; y < 8; y++ {
		sy := b.Min.Y + (y*h)/8 + h/16
		if sy >= b.Max.Y {
			sy = b.Max.Y - 1
		}
		for x := 0; x < 9; x++ {
			sx := b.Min.X + (x*w)/9 + w/18
			if sx >= b.Max.X {
				sx = b.Max.X - 1
			}
			r, g, bl, _ := img.At(sx, sy).RGBA()
			// Standard Rec. 601 luminance.
			grid[y][x] = (299*r + 587*g + 114*bl) / 1000
		}
	}

	var hash uint64
	bitIdx := 0
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			if grid[y][x] > grid[y][x+1] {
				hash |= 1 << bitIdx
			}
			bitIdx++
		}
	}
	return hash
}

// HammingDistance returns the number of differing bits between two 64-bit dHashes.
func HammingDistance(a, b uint64) int {
	return bits.OnesCount64(a ^ b)
}
