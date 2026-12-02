package exif

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestComposeOrientation(t *testing.T) {
	// Normal (1) -> +90 = 6 -> +90 = 3 -> +90 = 8 -> +90 = 1
	if got := ComposeOrientation(1, 90); got != 6 {
		t.Errorf("1 + 90 = %d, want 6", got)
	}
	if got := ComposeOrientation(6, 90); got != 3 {
		t.Errorf("6 + 90 = %d, want 3", got)
	}
	if got := ComposeOrientation(1, 270); got != 8 {
		t.Errorf("1 + 270 = %d, want 8", got)
	}
	if got := ComposeOrientation(2, 90); got != 7 {
		t.Errorf("2 + 90 = %d, want 7", got)
	}
}

func TestRotateJPEGInPlace(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "test.jpg")
	raw := buildMinimalJPEGWithExif("Canon", "Test", "2020:01:02 03:04:05", 1)
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	wantMtime := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	_ = os.Chtimes(p, wantMtime, wantMtime)

	newOrient, err := RotateJPEGInPlace(p, 90)
	if err != nil {
		t.Fatalf("RotateJPEGInPlace failed: %v", err)
	}
	if newOrient != 6 {
		t.Errorf("newOrient = %d, want 6", newOrient)
	}

	meta, err := ParseFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Orientation != 6 {
		t.Errorf("parsed Orientation = %d, want 6", meta.Orientation)
	}
	info, _ := os.Stat(p)
	if !info.ModTime().Equal(wantMtime) {
		t.Errorf("mtime changed: got %v, want %v", info.ModTime(), wantMtime)
	}
}
