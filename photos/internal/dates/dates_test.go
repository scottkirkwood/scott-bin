package dates

import (
	"testing"
	"time"
)

func TestAnalyzeDates(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	// 1. GoPro reset date
	goproReset := time.Date(2012, 1, 1, 0, 12, 0, 0, time.UTC)
	a := Analyze("Pictures/2012/01/GOPR0123.JPG", goproReset, "exif_original", "GoPro", "HD2", now)
	if !a.IsGoPro {
		t.Errorf("expected IsGoPro=true")
	}
	if a.Status != "gopro_possible_reset" {
		t.Errorf("Status = %q, want gopro_possible_reset", a.Status)
	}

	// 2. 1969 epoch reset path with filename date
	a2 := Analyze("Pictures/1969/12/31/IMG_20100704_120000.jpg", time.Time{}, "", "", "", now)
	if a2.DateSource != "filename" {
		t.Errorf("DateSource = %q, want filename", a2.DateSource)
	}
	if a2.FilenameDate != "2010-07-04" {
		t.Errorf("FilenameDate = %q, want 2010-07-04", a2.FilenameDate)
	}
	if a2.Status != "path_epoch_reset" {
		t.Errorf("Status = %q, want path_epoch_reset", a2.Status)
	}

	// 3. NormalizedStem
	a3 := Analyze("Photos/2008/IMG_1234 (1)-crop.jpg", time.Time{}, "", "", "", now)
	if a3.NormalizedStem != "img_1234" {
		t.Errorf("NormalizedStem = %q, want img_1234", a3.NormalizedStem)
	}
}
