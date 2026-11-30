package imghash

import (
	"image"
	"image/color"
	"math"
	"testing"
)

func makeSyntheticScene(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			fx := float64(x) / float64(w)
			fy := float64(y) / float64(h)
			// Rich non-periodic pattern (mountain + sun + diagonal texture)
			v := 120.0 + 70.0*math.Sin(fx*5.0+fy*2.0) + 40.0*math.Cos(fy*7.0-fx*3.0)
			if (fx-0.7)*(fx-0.7)+(fy-0.25)*(fy-0.25) < 0.015 {
				v = 245
			}
			if v < 0 {
				v = 0
			} else if v > 255 {
				v = 255
			}
			u := uint8(v)
			img.SetRGBA(x, y, color.RGBA{R: u, G: u, B: u, A: 255})
		}
	}
	return img
}

func TestPerceptualAndCropDetection(t *testing.T) {
	orig := makeSyntheticScene(400, 300)
	fpOrig := Compute(orig, 1)

	// 1. Brightened / cleaned-up version (same framing)
	cleaned := image.NewRGBA(orig.Bounds())
	for y := 0; y < 300; y++ {
		for x := 0; x < 400; x++ {
			c := orig.RGBAAt(x, y)
			v := int(float64(c.R)*0.85 + 20)
			if v > 255 {
				v = 255
			}
			u := uint8(v)
			cleaned.SetRGBA(x, y, color.RGBA{R: u, G: u, B: u, A: 255})
		}
	}
	fpClean := Compute(cleaned, 1)

	if d := HammingDistance(fpOrig.DHash, fpClean.DHash); d > 4 {
		t.Errorf("expected small DHash distance for cleaned image, got %d", d)
	}
	if ncc := ThumbNCC(fpOrig, fpClean); ncc < 0.95 {
		t.Errorf("expected high ThumbNCC for cleaned image, got %.3f", ncc)
	}

	// 2. Cropped version (e.g. [80..320, 40..240] -> 240x200)
	cropRect := image.Rect(0, 0, 240, 200)
	cropped := image.NewRGBA(cropRect)
	for y := 0; y < 200; y++ {
		for x := 0; x < 240; x++ {
			cropped.SetRGBA(x, y, orig.RGBAAt(x+80, y+40))
		}
	}
	fpCrop := Compute(cropped, 1)

	ok, score := DetectCrop(fpOrig, fpCrop)
	if !ok {
		t.Errorf("expected DetectCrop to match cropped region, got ok=false (score=%.3f)", score)
	}

	// 3. Unrelated gradient image should NOT match
	other := image.NewRGBA(image.Rect(0, 0, 240, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 240; x++ {
			u := uint8((x * 255) / 240)
			other.SetRGBA(x, y, color.RGBA{R: u, G: u, B: u, A: 255})
		}
	}
	fpOther := Compute(other, 1)
	if ok, score := DetectCrop(fpOrig, fpOther); ok {
		t.Errorf("expected DetectCrop to reject unrelated image, got ok=true (score=%.3f)", score)
	}
}
