package exif

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRotateJPEGLosslessWithoutExif(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "plain.jpg")

	img := image.NewRGBA(image.Rect(0, 0, 16, 8))
	img.Set(0, 0, color.RGBA{R: 220, G: 30, B: 40, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Date(2021, 5, 1, 10, 0, 0, 0, time.UTC)
	_ = os.Chtimes(p, oldTime, oldTime)

	orient, err := RotateJPEGLossless(p, 90, true)
	if err != nil {
		t.Fatalf("RotateJPEGLossless on plain JPEG failed: %v", err)
	}
	if orient != 6 {
		t.Fatalf("orient = %d, want 6", orient)
	}

	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().After(oldTime) {
		t.Errorf("expected mtime to advance when bumpMtime=true, got %v", st.ModTime())
	}

	meta, err := ParseFile(p)
	if err != nil {
		t.Fatalf("ParseFile failed: %v", err)
	}
	if meta.Orientation != 6 {
		t.Errorf("parsed Orientation = %d, want 6", meta.Orientation)
	}

	// Ensure image/jpeg still decodes cleanly.
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dec, err := jpeg.Decode(f)
	if err != nil {
		t.Fatalf("jpeg.Decode failed after injecting EXIF: %v", err)
	}
	if dec.Bounds().Dx() != 16 || dec.Bounds().Dy() != 8 {
		t.Errorf("unexpected decoded bounds: %v", dec.Bounds())
	}

	// Second rotation by 270 brings orientation back to 1.
	orient2, err := RotateJPEGLossless(p, 270, true)
	if err != nil || orient2 != 1 {
		t.Fatalf("second RotateJPEGLossless = (%d, %v), want (1, nil)", orient2, err)
	}
}

func TestRotateJPEGLosslessExifMissingOrientationTag(t *testing.T) {
	// Build a JPEG with an EXIF IFD0 containing Make + ExifIFDPointer (DateTimeOriginal), but NO Orientation tag.
	var tiff bytes.Buffer
	bo := binary.LittleEndian
	tiff.Write([]byte{'I', 'I', 0x2A, 0x00})
	binary.Write(&tiff, bo, uint32(8))
	const count = 2
	dataOff := uint32(8 + 2 + count*12 + 4)
	makeStr := append([]byte("Nikon"), 0)
	exifOff := dataOff + uint32(len(makeStr))

	binary.Write(&tiff, bo, uint16(count))
	// tagMake (0x010F)
	binary.Write(&tiff, bo, uint16(tagMake))
	binary.Write(&tiff, bo, uint16(2))
	binary.Write(&tiff, bo, uint32(len(makeStr)))
	binary.Write(&tiff, bo, dataOff)
	// tagExifIFDPointer (0x8769)
	binary.Write(&tiff, bo, uint16(tagExifIFDPointer))
	binary.Write(&tiff, bo, uint16(4))
	binary.Write(&tiff, bo, uint32(1))
	binary.Write(&tiff, bo, exifOff)
	binary.Write(&tiff, bo, uint32(0))
	tiff.Write(makeStr)

	dateBytes := append([]byte("2022:08:15 14:30:00"), 0)
	dateOff := uint32(tiff.Len()) + 2 + 12 + 4
	binary.Write(&tiff, bo, uint16(1))
	binary.Write(&tiff, bo, uint16(tagDateTimeOriginal))
	binary.Write(&tiff, bo, uint16(2))
	binary.Write(&tiff, bo, uint32(len(dateBytes)))
	binary.Write(&tiff, bo, dateOff)
	binary.Write(&tiff, bo, uint32(0))
	tiff.Write(dateBytes)

	img := image.NewRGBA(image.Rect(0, 0, 12, 10))
	var jbuf bytes.Buffer
	_ = jpeg.Encode(&jbuf, img, nil)
	payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	withExif := InjectExifAPP1(jbuf.Bytes(), payload)

	tmp := t.TempDir()
	p := filepath.Join(tmp, "nikon.jpg")
	if err := os.WriteFile(p, withExif, 0o644); err != nil {
		t.Fatal(err)
	}

	orient, err := RotateJPEGLossless(p, 90, true)
	if err != nil || orient != 6 {
		t.Fatalf("RotateJPEGLossless = (%d, %v), want (6, nil)", orient, err)
	}

	meta, err := ParseFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Orientation != 6 {
		t.Errorf("Orientation = %d, want 6", meta.Orientation)
	}
	if meta.Make != "Nikon" {
		t.Errorf("Make = %q, want Nikon", meta.Make)
	}
	if meta.DateTimeOriginal.Year() != 2022 {
		t.Errorf("DateTimeOriginal lost: %v", meta.DateTimeOriginal)
	}
}

func TestExtractNormalizeInjectExif(t *testing.T) {
	orig := buildMinimalJPEGWithExif("Sony Corp", "Alpha 7C", "2024:03:10 09:15:00", 6)
	app1 := ExtractExifAPP1(orig)
	if len(app1) == 0 {
		t.Fatal("expected non-empty Exif APP1")
	}
	norm := NormalizeExifPayloadForEditedJPEG(app1, 800, 600)

	img := image.NewRGBA(image.Rect(0, 0, 32, 24))
	var enc bytes.Buffer
	if err := jpeg.Encode(&enc, img, &jpeg.Options{Quality: 92}); err != nil {
		t.Fatal(err)
	}
	out := InjectExifAPP1(enc.Bytes(), norm)
	meta, err := Parse(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if meta.Orientation != 1 {
		t.Errorf("normalized Orientation = %d, want 1", meta.Orientation)
	}
	if meta.Make != "Sony Corp" || meta.Model != "Alpha 7C" {
		t.Errorf("Make/Model = %s / %s", meta.Make, meta.Model)
	}
	if meta.DateTimeOriginal.Year() != 2024 {
		t.Errorf("DateTimeOriginal = %v", meta.DateTimeOriginal)
	}
}
