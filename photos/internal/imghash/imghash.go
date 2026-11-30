package imghash

import (
	"image"
	"math"
	"math/bits"
)

const ThumbSize = 32

// Fingerprint holds perceptual hashes and a compact grayscale thumbnail.
type Fingerprint struct {
	DHash       uint64
	AHash       uint64
	CenterDHash uint64
	Thumb       [ThumbSize * ThumbSize]uint8
	StdDev      float64
	Width       int
	Height      int
	Valid       bool
}

// Compute builds a Fingerprint from an image, applying EXIF orientation (1..8).
func Compute(img image.Image, orientation int) Fingerprint {
	b := img.Bounds()
	w := b.Dx()
	h := b.Dy()
	if w <= 0 || h <= 0 {
		return Fingerprint{}
	}

	effW, effH := w, h
	if orientation >= 5 && orientation <= 8 {
		effW, effH = h, w
	}

	var fp Fingerprint
	fp.Width = effW
	fp.Height = effH
	fp.Valid = true

	// Build 32x32 grayscale thumbnail (oriented).
	var sum float64
	for ty := 0; ty < ThumbSize; ty++ {
		for tx := 0; tx < ThumbSize; tx++ {
			v := sampleOrientedGray(img, b, w, h, orientation, (float64(tx)+0.5)/ThumbSize, (float64(ty)+0.5)/ThumbSize)
			fp.Thumb[ty*ThumbSize+tx] = v
			sum += float64(v)
		}
	}
	mean := sum / float64(ThumbSize*ThumbSize)
	var sq float64
	for _, v := range fp.Thumb {
		d := float64(v) - mean
		sq += d * d
	}
	fp.StdDev = math.Sqrt(sq / float64(ThumbSize*ThumbSize))

	// Compute 9x8 dHash.
	fp.DHash = computeDHashFromFunc(func(fx, fy float64) uint8 {
		return sampleOrientedGray(img, b, w, h, orientation, fx, fy)
	}, 0, 0, 1, 1)

	// Compute 9x8 CenterDHash (central 60% x 60%).
	fp.CenterDHash = computeDHashFromFunc(func(fx, fy float64) uint8 {
		return sampleOrientedGray(img, b, w, h, orientation, fx, fy)
	}, 0.2, 0.2, 0.6, 0.6)

	// Compute 8x8 aHash.
	var g8 [64]uint8
	var s8 int
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			v := sampleOrientedGray(img, b, w, h, orientation, (float64(x)+0.5)/8.0, (float64(y)+0.5)/8.0)
			g8[y*8+x] = v
			s8 += int(v)
		}
	}
	avg8 := uint8(s8 / 64)
	var ahash uint64
	for i := 0; i < 64; i++ {
		if g8[i] >= avg8 {
			ahash |= 1 << uint(i)
		}
	}
	fp.AHash = ahash

	return fp
}

func computeDHashFromFunc(sample func(fx, fy float64) uint8, x0, y0, cw, ch float64) uint64 {
	var hash uint64
	bit := uint(0)
	for y := 0; y < 8; y++ {
		fy := y0 + ((float64(y)+0.5)/8.0)*ch
		prev := sample(x0+(0.5/9.0)*cw, fy)
		for x := 1; x < 9; x++ {
			fx := x0 + ((float64(x)+0.5)/9.0)*cw
			cur := sample(fx, fy)
			if cur > prev {
				hash |= 1 << bit
			}
			bit++
			prev = cur
		}
	}
	return hash
}

func sampleOrientedGray(img image.Image, b image.Rectangle, w, h, orientation int, fx, fy float64) uint8 {
	// Map normalized oriented (fx, fy) in [0,1) to raw image (rx, ry) in [0,1).
	var rx, ry float64
	switch orientation {
	case 2: // Flip horizontal
		rx, ry = 1.0-fx, fy
	case 3: // Rotate 180
		rx, ry = 1.0-fx, 1.0-fy
	case 4: // Flip vertical
		rx, ry = fx, 1.0-fy
	case 5: // Transpose
		rx, ry = fy, fx
	case 6: // Rotate 90 CW
		rx, ry = fy, 1.0-fx
	case 7: // Transverse
		rx, ry = 1.0-fy, 1.0-fx
	case 8: // Rotate 270 CW
		rx, ry = 1.0-fy, fx
	default: // 1 or unknown
		rx, ry = fx, fy
	}

	px := b.Min.X + int(rx*float64(w))
	py := b.Min.Y + int(ry*float64(h))
	if px < b.Min.X {
		px = b.Min.X
	} else if px >= b.Max.X {
		px = b.Max.X - 1
	}
	if py < b.Min.Y {
		py = b.Min.Y
	} else if py >= b.Max.Y {
		py = b.Max.Y - 1
	}

	r, g, bl, _ := img.At(px, py).RGBA()
	// ITU-R BT.601 luma in 0..255
	luma := (299*r + 587*g + 114*bl) / 1000
	return uint8(luma >> 8)
}

// HammingDistance returns the number of differing bits between two 64-bit hashes.
func HammingDistance(a, b uint64) int {
	return bits.OnesCount64(a ^ b)
}

// ThumbNCC computes Normalized Cross-Correlation between two 32x32 thumbnails.
func ThumbNCC(a, b Fingerprint) float64 {
	if !a.Valid || !b.Valid || a.StdDev < 8.0 || b.StdDev < 8.0 {
		return 0
	}
	var sumA, sumB float64
	const n = float64(ThumbSize * ThumbSize)
	for i := 0; i < ThumbSize*ThumbSize; i++ {
		sumA += float64(a.Thumb[i])
		sumB += float64(b.Thumb[i])
	}
	meanA := sumA / n
	meanB := sumB / n

	var num, denA, denB float64
	for i := 0; i < ThumbSize*ThumbSize; i++ {
		da := float64(a.Thumb[i]) - meanA
		db := float64(b.Thumb[i]) - meanB
		num += da * db
		denA += da * da
		denB += db * db
	}
	den := math.Sqrt(denA * denB)
	if den == 0 {
		return 0
	}
	return num / den
}

// DetectCrop checks whether small is a cropped (or cleaned-up) version of large.
// Returns (isCrop, nccScore).
func DetectCrop(large, small Fingerprint) (bool, float64) {
	if !large.Valid || !small.Valid {
		return false, 0
	}
	if large.StdDev < 12.0 || small.StdDev < 12.0 {
		return false, 0
	}
	if large.Width <= 0 || large.Height <= 0 || small.Width <= 0 || small.Height <= 0 {
		return false, 0
	}

	largeAspect := float64(large.Width) / float64(large.Height)
	smallAspect := float64(small.Width) / float64(small.Height)

	// Normalized box of aspect ratio smallAspect inside [0,1]x[0,1] of largeAspect:
	// (fw * large.W) / (fh * large.H) = smallAspect  =>  fw / fh = smallAspect / largeAspect
	ratio := smallAspect / largeAspect
	var maxFW, maxFH float64
	if ratio >= 1.0 {
		maxFW = 1.0
		maxFH = 1.0 / ratio
	} else {
		maxFH = 1.0
		maxFW = ratio
	}

	bestNCC := 0.0
	// Search scales from 0.35 to 1.0 of the maximum fitting box.
	for scale := 0.35; scale <= 1.001; scale += 0.08 {
		fw := maxFW * scale
		fh := maxFH * scale
		if fw < 0.25 || fh < 0.25 {
			continue
		}
		// Sample grid size: 12x12 is fast and accurate enough for structural verification.
		const grid = 12
		maxX := 1.0 - fw
		maxY := 1.0 - fh
		stepX := 0.06
		stepY := 0.06
		if maxX < 0.001 {
			stepX = 1.0
		}
		if maxY < 0.001 {
			stepY = 1.0
		}

		for oy := 0.0; oy <= maxY+0.001; oy += stepY {
			for ox := 0.0; ox <= maxX+0.001; ox += stepX {
				ncc := patchMatchScore(large, small, ox, oy, fw, fh, grid)
				if ncc > bestNCC {
					bestNCC = ncc
				}
			}
		}
	}

	return bestNCC >= 0.91, bestNCC
}

func patchMatchScore(large, small Fingerprint, ox, oy, fw, fh float64, grid int) float64 {
	n := float64(grid * grid)
	var sumL, sumS float64
	var valsL [144]float64
	var valsS [144]float64

	idx := 0
	for gy := 0; gy < grid; gy++ {
		sy := (float64(gy) + 0.5) / float64(grid)
		ly := oy + sy*fh
		for gx := 0; gx < grid; gx++ {
			sx := (float64(gx) + 0.5) / float64(grid)
			lx := ox + sx*fw

			vl := bilinearThumb(large.Thumb[:], lx, ly)
			vs := bilinearThumb(small.Thumb[:], sx, sy)
			valsL[idx] = vl
			valsS[idx] = vs
			sumL += vl
			sumS += vs
			idx++
		}
	}

	meanL := sumL / n
	meanS := sumS / n
	var num, denL, denS float64
	for i := 0; i < grid*grid; i++ {
		dl := valsL[i] - meanL
		ds := valsS[i] - meanS
		num += dl * ds
		denL += dl * dl
		denS += ds * ds
	}
	den := math.Sqrt(denL * denS)
	if den < 1e-6 {
		return 0
	}
	// Reject patches with very low contrast in the cropped region of large.
	if math.Sqrt(denL/n) < 12.0 {
		return 0
	}
	lumaNCC := num / den
	if lumaNCC < 0.91 {
		return lumaNCC
	}

	// Verify 2D edge/gradient correlation so smooth 1D ramps don't false-match.
	var gNum, gDenL, gDenS float64
	for gy := 0; gy < grid-1; gy++ {
		for gx := 0; gx < grid-1; gx++ {
			i := gy*grid + gx
			dlx := valsL[i+1] - valsL[i]
			dsx := valsS[i+1] - valsS[i]
			dly := valsL[i+grid] - valsL[i]
			dsy := valsS[i+grid] - valsS[i]
			gNum += dlx*dsx + dly*dsy
			gDenL += dlx*dlx + dly*dly
			gDenS += dsx*dsx + dsy*dsy
		}
	}
	gDen := math.Sqrt(gDenL * gDenS)
	if gDen < 1e-6 {
		return 0
	}
	gradNCC := gNum / gDen
	if gradNCC < 0.80 {
		return gradNCC
	}
	return lumaNCC
}

func bilinearThumb(thumb []uint8, fx, fy float64) float64 {
	x := fx*float64(ThumbSize) - 0.5
	y := fy*float64(ThumbSize) - 0.5
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	x0 := int(x)
	y0 := int(y)
	if x0 >= ThumbSize-1 {
		x0 = ThumbSize - 2
	}
	if y0 >= ThumbSize-1 {
		y0 = ThumbSize - 2
	}
	dx := x - float64(x0)
	dy := y - float64(y0)

	v00 := float64(thumb[y0*ThumbSize+x0])
	v10 := float64(thumb[y0*ThumbSize+x0+1])
	v01 := float64(thumb[(y0+1)*ThumbSize+x0])
	v11 := float64(thumb[(y0+1)*ThumbSize+x0+1])

	top := v00*(1-dx) + v10*dx
	bot := v01*(1-dx) + v11*dx
	return top*(1-dy) + bot*dy
}
