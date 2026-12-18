package imgedit

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"

	"photos/internal/exif"
)

func TestVaultBackupChainedEditAndRevert(t *testing.T) {
	tmp := t.TempDir()
	libRoot := filepath.Join(tmp, "organized")
	origRoot := filepath.Join(tmp, "originals")
	v := Vault{LibraryRoot: libRoot, OriginalsRoot: origRoot}

	if _, err := v.LibraryPath("../outside.jpg"); err == nil {
		t.Fatal("expected path traversal error")
	}

	rel := "2023/07/IMG_0042.JPG"
	libFile, err := v.LibraryPath(rel)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(libFile), 0o755); err != nil {
		t.Fatal(err)
	}
	pristine := []byte("PRISTINE-ORIGINAL-JPEG-BYTES")
	if err := os.WriteFile(libFile, pristine, 0o644); err != nil {
		t.Fatal(err)
	}

	if v.HasOriginal(rel) {
		t.Fatal("expected HasOriginal=false before edit")
	}

	// First edit backs up original.
	origPath, created, err := v.EnsureBackedUp(rel)
	if err != nil || !created {
		t.Fatalf("first EnsureBackedUp: created=%v err=%v", created, err)
	}
	if !v.HasOriginal(rel) {
		t.Fatal("expected HasOriginal=true after backup")
	}

	// Simulate first edit modifying organized file.
	if err := os.WriteFile(libFile, []byte("EDITED-V1"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Second edit must NOT overwrite the pristine original in originals/.
	_, created2, err := v.EnsureBackedUp(rel)
	if err != nil || created2 {
		t.Fatalf("second EnsureBackedUp should keep existing original: created=%v err=%v", created2, err)
	}
	savedOrig, err := os.ReadFile(origPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(savedOrig, pristine) {
		t.Fatalf("original backup was overwritten: got %q, want %q", savedOrig, pristine)
	}

	// Revert restores pristine bytes to organized/ and cleans up originals/.
	if err := v.Revert(rel); err != nil {
		t.Fatalf("Revert failed: %v", err)
	}
	if v.HasOriginal(rel) {
		t.Fatal("expected HasOriginal=false after revert")
	}
	restored, err := os.ReadFile(libFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(restored, pristine) {
		t.Fatalf("restored bytes = %q, want %q", restored, pristine)
	}
}

func TestVaultTrashAndUntrashWithXMPAndOriginal(t *testing.T) {
	tmp := t.TempDir()
	libRoot := filepath.Join(tmp, "organized")
	origRoot := filepath.Join(tmp, "originals")
	trashRoot := filepath.Join(tmp, "trash")
	v := Vault{LibraryRoot: libRoot, OriginalsRoot: origRoot, TrashRoot: trashRoot}

	rel := "2023/08/IMG_0099.JPG"
	libFile, err := v.LibraryPath(rel)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(libFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(libFile, []byte("EDITED-JPG"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(libFile+".xmp", []byte("<xmp/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	origFile, _ := v.OriginalPath(rel)
	if err := os.MkdirAll(filepath.Dir(origFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(origFile, []byte("ORIG-JPG"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := v.Trash(rel); err != nil {
		t.Fatalf("Trash failed: %v", err)
	}
	if _, err := os.Stat(libFile); !os.IsNotExist(err) {
		t.Fatal("expected library file removed after Trash")
	}
	if _, err := os.Stat(libFile + ".xmp"); !os.IsNotExist(err) {
		t.Fatal("expected library .xmp removed after Trash")
	}
	if v.HasOriginal(rel) {
		t.Fatal("expected original moved with trashed file")
	}

	// Undo (Untrash) must restore photo, .xmp sidecar, AND original backup!
	if err := v.Untrash(rel); err != nil {
		t.Fatalf("Untrash failed: %v", err)
	}
	gotJPG, err := os.ReadFile(libFile)
	if err != nil || string(gotJPG) != "EDITED-JPG" {
		t.Fatalf("restored JPG = %q, err=%v", gotJPG, err)
	}
	gotXMP, err := os.ReadFile(libFile + ".xmp")
	if err != nil || string(gotXMP) != "<xmp/>" {
		t.Fatalf("restored XMP = %q, err=%v", gotXMP, err)
	}
	if !v.HasOriginal(rel) {
		t.Fatal("expected original backup restored to originals/ on Untrash")
	}
}

func TestToneLUTMonotonicSpline(t *testing.T) {
	lut, id := BuildToneLUT(0, 0, nil)
	if !id || lut[0] != 0 || lut[128] != 128 || lut[255] != 255 {
		t.Fatalf("expected identity LUT, id=%v lut[128]=%d", id, lut[128])
	}

	// Midtone lift curve: (0,0) -> (0.5, 0.75) -> (1,1)
	lut2, id2 := BuildToneLUT(0, 0, [][2]float64{{0, 0}, {0.5, 0.75}, {1, 1}})
	if id2 {
		t.Fatal("expected non-identity LUT")
	}
	if lut2[0] != 0 || lut2[255] != 255 {
		t.Errorf("endpoints shifted: %d .. %d", lut2[0], lut2[255])
	}
	if lut2[128] < 180 || lut2[128] > 200 {
		t.Errorf("expected midpoint near 191, got %d", lut2[128])
	}
	// Monotonic non-decreasing check:
	for i := 1; i < 256; i++ {
		if lut2[i] < lut2[i-1] {
			t.Fatalf("spline LUT non-monotonic at %d: %d < %d", i, lut2[i], lut2[i-1])
		}
	}
}

func TestApplyCropRotateCurveAndThumbnail(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 200, 120))
	for y := 0; y < 120; y++ {
		for x := 0; x < 200; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 100, A: 255})
		}
	}

	// 1. Straight crop + brightness lift
	c := CropRect{X: 0.25, Y: 0.25, W: 0.5, H: 0.5}
	cropped, err := Apply(src, EditParams{
		Crop:       &c,
		Brightness: 0.2,
	})
	if err != nil {
		t.Fatalf("Apply straight crop failed: %v", err)
	}
	if cropped.Bounds().Dx() != 100 || cropped.Bounds().Dy() != 60 {
		t.Fatalf("cropped size = %dx%d, want 100x60", cropped.Bounds().Dx(), cropped.Bounds().Dy())
	}

	// 2. Horizon straighten (-3.5 deg) with auto-inscribed crop
	rotated, err := Apply(src, EditParams{
		AngleDeg: -3.5,
		Curve:    [][2]float64{{0, 0}, {0.5, 0.6}, {1, 1}},
	})
	if err != nil {
		t.Fatalf("Apply rotated crop failed: %v", err)
	}
	if rotated.Bounds().Dx() >= 200 || rotated.Bounds().Dx() < 170 {
		t.Errorf("unexpected inscribed rotated width: %d", rotated.Bounds().Dx())
	}

	// 3. WriteJPEGWithExif and DecodeOrientedJPEG round-trip
	tmp := t.TempDir()
	outPath := filepath.Join(tmp, "out.jpg")
	if err := WriteJPEGWithExif(outPath, rotated, nil, 92); err != nil {
		t.Fatal(err)
	}
	// Rotate losslessly by 90 CW (Orientation=6), then verify DecodeOrientedJPEG returns swapped WxH upright pixels!
	if _, err := exif.RotateJPEGLossless(outPath, 90, true); err != nil {
		t.Fatal(err)
	}
	dec, _, err := DecodeOrientedJPEG(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if dec.Bounds().Dx() != rotated.Bounds().Dy() || dec.Bounds().Dy() != rotated.Bounds().Dx() {
		t.Errorf("DecodeOrientedJPEG after 90 CW = %dx%d, want %dx%d",
			dec.Bounds().Dx(), dec.Bounds().Dy(), rotated.Bounds().Dy(), rotated.Bounds().Dx())
	}

	// 4. Thumbnail generation
	thumbBytes, err := MakeThumbnail(src, 80)
	if err != nil {
		t.Fatalf("MakeThumbnail failed: %v", err)
	}
	thumbImg, err := jpeg.Decode(bytes.NewReader(thumbBytes))
	if err != nil {
		t.Fatal(err)
	}
	if thumbImg.Bounds().Dx() != 80 || thumbImg.Bounds().Dy() != 48 {
		t.Errorf("thumb size = %dx%d, want 80x48", thumbImg.Bounds().Dx(), thumbImg.Bounds().Dy())
	}
}
