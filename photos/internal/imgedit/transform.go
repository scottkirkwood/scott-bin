package imgedit

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"math"
	"os"
	"runtime"
	"sync"

	"photos/internal/exif"
)

// CropRect defines a normalized rectangle in [0..1] screen coordinates of the upright (W x H) image frame.
type CropRect struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// EditParams specifies horizon rotation, crop, and brightness/curve adjustments.
type EditParams struct {
	AngleDeg   float64      `json:"angle_deg"` // clockwise rotation in degrees (e.g. -45..+45)
	Crop       *CropRect    `json:"crop,omitempty"`
	Brightness float64      `json:"brightness"` // -1..+1
	Contrast   float64      `json:"contrast"`   // -1..+1
	Curve      [][2]float64 `json:"curve,omitempty"`
	Quality    int          `json:"quality,omitempty"` // default 95
}

// DecodeOrientedJPEG reads an image file (JPEG, or PNG/GIF misnamed with a .jpg extension),
// extracts any raw Exif APP1 payload, decodes pixels, and physically applies EXIF Orientation (1..8)
// so returned pixels have Orientation=1.
func DecodeOrientedJPEG(path string) (*image.NRGBA, []byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var meta exif.Metadata
	var exifPayload []byte
	isJPEG := len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xD8
	if isJPEG {
		meta, _ = exif.Parse(bytes.NewReader(raw))
		exifPayload = exif.ExtractExifAPP1(raw)
	}

	var src image.Image
	if isJPEG {
		src, err = jpeg.Decode(bytes.NewReader(raw))
	} else {
		src, _, err = image.Decode(bytes.NewReader(raw))
	}
	if err != nil {
		return nil, nil, fmt.Errorf("decode image %s: %w", path, err)
	}
	nrgba := toNRGBA(src)
	oriented := applyExifOrientation(nrgba, meta.Orientation)
	return oriented, exifPayload, nil
}

func toNRGBA(src image.Image) *image.NRGBA {
	if n, ok := src.(*image.NRGBA); ok && n.Bounds().Min.X == 0 && n.Bounds().Min.Y == 0 {
		return n
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))

	// Fast path for *image.YCbCr (standard output of image/jpeg.Decode).
	if ycbcr, ok := src.(*image.YCbCr); ok {
		parallelRows(h, func(yStart, yEnd int) {
			for y := yStart; y < yEnd; y++ {
				sy := b.Min.Y + y
				rowOff := y * dst.Stride
				for x := 0; x < w; x++ {
					sx := b.Min.X + x
					yi := ycbcr.YOffset(sx, sy)
					ci := ycbcr.COffset(sx, sy)
					r, g, bl := color.YCbCrToRGB(ycbcr.Y[yi], ycbcr.Cb[ci], ycbcr.Cr[ci])
					i := rowOff + x*4
					dst.Pix[i+0] = r
					dst.Pix[i+1] = g
					dst.Pix[i+2] = bl
					dst.Pix[i+3] = 255
				}
			}
		})
		return dst
	}

	parallelRows(h, func(yStart, yEnd int) {
		for y := yStart; y < yEnd; y++ {
			rowOff := y * dst.Stride
			for x := 0; x < w; x++ {
				r, g, bl, a := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
				i := rowOff + x*4
				dst.Pix[i+0] = uint8(r >> 8)
				dst.Pix[i+1] = uint8(g >> 8)
				dst.Pix[i+2] = uint8(bl >> 8)
				dst.Pix[i+3] = uint8(a >> 8)
			}
		}
	})
	return dst
}

func applyExifOrientation(src *image.NRGBA, orient int) *image.NRGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	switch orient {
	case 0, 1:
		return src
	case 2: // Flip horizontal
		dst := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				copyPixel(dst, x, y, src, w-1-x, y)
			}
		}
		return dst
	case 3: // Rotate 180
		dst := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				copyPixel(dst, x, y, src, w-1-x, h-1-y)
			}
		}
		return dst
	case 4: // Flip vertical
		dst := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				copyPixel(dst, x, y, src, x, h-1-y)
			}
		}
		return dst
	case 5: // Transpose (flip across top-left to bottom-right diagonal)
		dst := image.NewNRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				copyPixel(dst, y, x, src, x, y)
			}
		}
		return dst
	case 6: // Rotate 90 CW
		dst := image.NewNRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				copyPixel(dst, h-1-y, x, src, x, y)
			}
		}
		return dst
	case 7: // Transverse
		dst := image.NewNRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				copyPixel(dst, h-1-y, w-1-x, src, x, y)
			}
		}
		return dst
	case 8: // Rotate 270 CW
		dst := image.NewNRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				copyPixel(dst, y, w-1-x, src, x, y)
			}
		}
		return dst
	default:
		return src
	}
}

func copyPixel(dst *image.NRGBA, dx, dy int, src *image.NRGBA, sx, sy int) {
	di := dy*dst.Stride + dx*4
	si := sy*src.Stride + sx*4
	copy(dst.Pix[di:di+4], src.Pix[si:si+4])
}

// MaxInscribedCrop computes the largest centered crop rectangle (maintaining the original image aspect ratio)
// strictly inside an upright W x H image rotated by angleDeg degrees.
func MaxInscribedCrop(w, h int, angleDeg float64) CropRect {
	if w <= 0 || h <= 0 || math.Abs(angleDeg) < 1e-6 {
		return CropRect{X: 0, Y: 0, W: 1, H: 1}
	}
	theta := math.Abs(angleDeg) * math.Pi / 180.0
	sinA, cosA := math.Sin(theta), math.Cos(theta)
	wf, hf := float64(w), float64(h)

	// For a centered rectangle of size (s*W, s*H) to lie inside the rotated W x H rectangle:
	// s*W*cosA + s*H*sinA <= W  =>  s <= W / (W*cosA + H*sinA)
	// s*W*sinA + s*H*cosA <= H  =>  s <= H / (W*sinA + H*cosA)
	s1 := wf / (wf*cosA + hf*sinA)
	s2 := hf / (wf*sinA + hf*cosA)
	s := math.Min(s1, s2)
	if s > 1 {
		s = 1
	}
	return CropRect{
		X: 0.5 * (1 - s),
		Y: 0.5 * (1 - s),
		W: s,
		H: s,
	}
}

// Apply transforms an upright NRGBA image with arbitrary-angle Catmull-Rom bicubic rotation,
// cropping, and monotonic spline tone curve adjustment in a single pass.
func Apply(src *image.NRGBA, p EditParams) (*image.NRGBA, error) {
	srcW, srcH := src.Bounds().Dx(), src.Bounds().Dy()
	if srcW <= 0 || srcH <= 0 {
		return nil, errors.New("empty source image")
	}

	crop := CropRect{X: 0, Y: 0, W: 1, H: 1}
	if p.Crop != nil {
		crop = *p.Crop
	} else if math.Abs(p.AngleDeg) >= 1e-6 {
		crop = MaxInscribedCrop(srcW, srcH, p.AngleDeg)
	}

	if crop.W <= 0.005 || crop.H <= 0.005 || crop.W > 1.5 || crop.H > 1.5 {
		return nil, fmt.Errorf("invalid crop dimensions (w=%.4f, h=%.4f)", crop.W, crop.H)
	}

	outW := int(math.Round(crop.W * float64(srcW)))
	outH := int(math.Round(crop.H * float64(srcH)))
	if outW < 1 {
		outW = 1
	}
	if outH < 1 {
		outH = 1
	}

	lut, lutIdentity := BuildToneLUT(p.Brightness, p.Contrast, p.Curve)
	noAngle := math.Abs(p.AngleDeg) < 1e-6

	// Fast integer sub-rectangle path when angle == 0.
	if noAngle {
		x0 := clampInt(int(math.Round(crop.X*float64(srcW))), 0, srcW-1)
		y0 := clampInt(int(math.Round(crop.Y*float64(srcH))), 0, srcH-1)
		if x0+outW > srcW {
			outW = srcW - x0
		}
		if y0+outH > srcH {
			outH = srcH - y0
		}
		dst := image.NewNRGBA(image.Rect(0, 0, outW, outH))
		parallelRows(outH, func(yStart, yEnd int) {
			for y := yStart; y < yEnd; y++ {
				sRow := (y0+y)*src.Stride + x0*4
				dRow := y * dst.Stride
				if lutIdentity {
					copy(dst.Pix[dRow:dRow+outW*4], src.Pix[sRow:sRow+outW*4])
				} else {
					for x := 0; x < outW; x++ {
						si := sRow + x*4
						di := dRow + x*4
						dst.Pix[di+0] = lut[src.Pix[si+0]]
						dst.Pix[di+1] = lut[src.Pix[si+1]]
						dst.Pix[di+2] = lut[src.Pix[si+2]]
						dst.Pix[di+3] = 255
					}
				}
			}
		})
		return dst, nil
	}

	theta := p.AngleDeg * math.Pi / 180.0
	cosT, sinT := math.Cos(theta), math.Sin(theta)
	cx, cy := float64(srcW)*0.5, float64(srcH)*0.5
	cropOriginX := crop.X * float64(srcW)
	cropOriginY := crop.Y * float64(srcH)

	dst := image.NewNRGBA(image.Rect(0, 0, outW, outH))
	parallelRows(outH, func(yStart, yEnd int) {
		for oy := yStart; oy < yEnd; oy++ {
			dy := (cropOriginY + float64(oy) + 0.5) - cy
			dRow := oy * dst.Stride
			for ox := 0; ox < outW; ox++ {
				dx := (cropOriginX + float64(ox) + 0.5) - cx
				// Inverse clockwise rotation back to source pixel space:
				sx := cx + dx*cosT + dy*sinT - 0.5
				sy := cy - dx*sinT + dy*cosT - 0.5
				r, g, b := sampleBicubic(src, srcW, srcH, sx, sy)
				if !lutIdentity {
					r = lut[r]
					g = lut[g]
					b = lut[b]
				}
				di := dRow + ox*4
				dst.Pix[di+0] = r
				dst.Pix[di+1] = g
				dst.Pix[di+2] = b
				dst.Pix[di+3] = 255
			}
		}
	})

	return dst, nil
}

func sampleBicubic(src *image.NRGBA, w, h int, sx, sy float64) (uint8, uint8, uint8) {
	ix := int(math.Floor(sx))
	iy := int(math.Floor(sy))
	fx := sx - float64(ix)
	fy := sy - float64(iy)

	wx := [4]float64{
		catmullRom(1 + fx),
		catmullRom(fx),
		catmullRom(1 - fx),
		catmullRom(2 - fx),
	}
	wy := [4]float64{
		catmullRom(1 + fy),
		catmullRom(fy),
		catmullRom(1 - fy),
		catmullRom(2 - fy),
	}

	var rAcc, gAcc, bAcc float64
	for j := 0; j < 4; j++ {
		py := clampInt(iy-1+j, 0, h-1)
		row := py * src.Stride
		wj := wy[j]
		var rx, gx, bx float64
		for i := 0; i < 4; i++ {
			px := clampInt(ix-1+i, 0, w-1)
			off := row + px*4
			wi := wx[i]
			rx += float64(src.Pix[off+0]) * wi
			gx += float64(src.Pix[off+1]) * wi
			bx += float64(src.Pix[off+2]) * wi
		}
		rAcc += rx * wj
		gAcc += gx * wj
		bAcc += bx * wj
	}
	return clampByte(rAcc), clampByte(gAcc), clampByte(bAcc)
}

func catmullRom(x float64) float64 {
	if x < 0 {
		x = -x
	}
	if x <= 1 {
		return 1.5*x*x*x - 2.5*x*x + 1.0
	}
	if x < 2 {
		return -0.5*x*x*x + 2.5*x*x - 4.0*x + 2.0
	}
	return 0
}

// WriteJPEGWithExif encodes img at the requested JPEG quality (default 95), injects normalized EXIF
// metadata (Orientation=1, updated dimensions), and writes dstPath atomically.
func WriteJPEGWithExif(dstPath string, img image.Image, origExifPayload []byte, quality int) error {
	if quality <= 0 || quality > 100 {
		quality = 95
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return fmt.Errorf("encode jpeg: %w", err)
	}
	outBytes := buf.Bytes()
	if len(origExifPayload) > 0 {
		b := img.Bounds()
		norm := exif.NormalizeExifPayloadForEditedJPEG(origExifPayload, b.Dx(), b.Dy())
		outBytes = exif.InjectExifAPP1(outBytes, norm)
	}

	perm := os.FileMode(0o644)
	if st, err := os.Stat(dstPath); err == nil {
		perm = st.Mode().Perm()
	}
	tmp := fmt.Sprintf("%s.edit.%d.tmp", dstPath, os.Getpid())
	if err := os.WriteFile(tmp, outBytes, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, dstPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// MakeThumbnail downsamples an upright NRGBA image using area-box averaging to fit within maxDim x maxDim.
func MakeThumbnail(src *image.NRGBA, maxDim int) ([]byte, error) {
	if maxDim <= 0 {
		maxDim = 420
	}
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	if sw <= 0 || sh <= 0 {
		return nil, errors.New("empty image")
	}

	dw, dh := sw, sh
	if sw > maxDim || sh > maxDim {
		if sw >= sh {
			dw = maxDim
			dh = int(math.Round(float64(sh) * float64(maxDim) / float64(sw)))
		} else {
			dh = maxDim
			dw = int(math.Round(float64(sw) * float64(maxDim) / float64(sh)))
		}
	}
	if dw < 1 {
		dw = 1
	}
	if dh < 1 {
		dh = 1
	}

	var thumb *image.NRGBA
	if dw == sw && dh == sh {
		thumb = src
	} else {
		thumb = image.NewNRGBA(image.Rect(0, 0, dw, dh))
		scaleX := float64(sw) / float64(dw)
		scaleY := float64(sh) / float64(dh)
		parallelRows(dh, func(yStart, yEnd int) {
			for dy := yStart; dy < yEnd; dy++ {
				sy0 := int(float64(dy) * scaleY)
				sy1 := int(math.Ceil(float64(dy+1) * scaleY))
				if sy1 <= sy0 {
					sy1 = sy0 + 1
				}
				if sy1 > sh {
					sy1 = sh
				}
				dRow := dy * thumb.Stride
				for dx := 0; dx < dw; dx++ {
					sx0 := int(float64(dx) * scaleX)
					sx1 := int(math.Ceil(float64(dx+1) * scaleX))
					if sx1 <= sx0 {
						sx1 = sx0 + 1
					}
					if sx1 > sw {
						sx1 = sw
					}
					var rSum, gSum, bSum, cnt int
					for sy := sy0; sy < sy1; sy++ {
						sRow := sy * src.Stride
						for sx := sx0; sx < sx1; sx++ {
							off := sRow + sx*4
							rSum += int(src.Pix[off+0])
							gSum += int(src.Pix[off+1])
							bSum += int(src.Pix[off+2])
							cnt++
						}
					}
					di := dRow + dx*4
					thumb.Pix[di+0] = uint8(rSum / cnt)
					thumb.Pix[di+1] = uint8(gSum / cnt)
					thumb.Pix[di+2] = uint8(bSum / cnt)
					thumb.Pix[di+3] = 255
				}
			}
		})
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, thumb, &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func parallelRows(height int, fn func(yStart, yEnd int)) {
	workers := runtime.NumCPU()
	if height < 64 || workers <= 1 {
		fn(0, height)
		return
	}
	if workers > height {
		workers = height
	}
	chunk := (height + workers - 1) / workers
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		y0 := w * chunk
		if y0 >= height {
			break
		}
		y1 := y0 + chunk
		if y1 > height {
			y1 = height
		}
		wg.Add(1)
		go func(a, b int) {
			defer wg.Done()
			fn(a, b)
		}(y0, y1)
	}
	wg.Wait()
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}
