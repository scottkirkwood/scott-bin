package organize

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeTestJPEG(t *testing.T, path string, seed uint8) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.SetRGBA(x, y, color.RGBA{R: seed + uint8(x), G: uint8(y * 3), B: seed, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBuildAndIncrementalAdd(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	dest := filepath.Join(tmp, "organized")
	catPath := filepath.Join(tmp, "catalog.tsv")

	writeTestJPEG(t, filepath.Join(src, "Pictures/2010/05/img1.jpg"), 10)
	if err := os.WriteFile(filepath.Join(src, "Pictures/2010/05/img1.jpg.xmp"), []byte("<xmp/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeTestJPEG(t, filepath.Join(src, "Photos/2010/05/img1_dupe.jpg"), 10)
	writeTestJPEG(t, filepath.Join(src, "Pictures/2010/05/img1_crop.jpg"), 20)
	writeTestJPEG(t, filepath.Join(src, "Pictures/1969/12/31/old.jpg"), 30)

	rows := []CatalogRow{
		{
			GroupID: "G1", Role: "MASTER", MatchType: "master", Confidence: 1.0,
			RelPath: "Pictures/2010/05/img1.jpg", SizeBytes: 100, SHA256: "aaaa1111bbbb2222",
			BestDate: "2010-05-14 10:20:30", DateSource: "exif_original", DateStatus: "ok", HasXMP: true,
		},
		{
			GroupID: "G1", Role: "DUPE", MatchType: "exact_sha256", Confidence: 1.0,
			RelPath: "Photos/2010/05/img1_dupe.jpg", SizeBytes: 100, SHA256: "aaaa1111bbbb2222",
		},
		{
			GroupID: "G1", Role: "CROP", MatchType: "crop", Confidence: 0.95,
			RelPath: "Pictures/2010/05/img1_crop.jpg", SizeBytes: 80, SHA256: "cccc3333dddd4444",
			BestDate: "2010-05-14 10:20:30", DateSource: "exif_original", DateStatus: "ok",
		},
		{
			GroupID: "U1", Role: "UNIQUE", MatchType: "unique", Confidence: 1.0,
			RelPath: "Pictures/1969/12/31/old.jpg", SizeBytes: 90, SHA256: "eeee5555ffff6666",
			BestDate: "1969-12-31 00:00:00", DateSource: "path", DateStatus: "epoch_reset",
		},
	}
	if err := WriteCatalogRowsTSV(catPath, rows, false); err != nil {
		t.Fatal(err)
	}

	stats, err := BuildFromCatalog(OrganizeOptions{
		CatalogPath:  catPath,
		SrcRoot:      src,
		DestRoot:     dest,
		IncludeEdits: true,
	})
	if err != nil {
		t.Fatalf("BuildFromCatalog failed: %v", err)
	}
	if stats.CopiedMasters != 2 || stats.CopiedEdits != 1 || stats.SkippedDupes != 1 || stats.CopiedXMPs != 1 || stats.MtimesSet != 2 {
		t.Fatalf("unexpected stats: %+v", stats)
	}

	masterDst := filepath.Join(dest, "2010/05/img1.jpg")
	info, err := os.Stat(masterDst)
	if err != nil {
		t.Fatalf("missing master dst: %v", err)
	}
	wantMtime := time.Date(2010, 5, 14, 10, 20, 30, 0, time.Local)
	if diff := info.ModTime().Sub(wantMtime); diff < -24*time.Hour || diff > 24*time.Hour {
		t.Errorf("mtime = %v, expected near %v", info.ModTime(), wantMtime)
	}
	if _, err := os.Stat(masterDst + ".xmp"); err != nil {
		t.Errorf("missing xmp sidecar at %s.xmp", masterDst)
	}
	if _, err := os.Stat(filepath.Join(dest, "2010/05/edits/img1_crop.jpg")); err != nil {
		t.Errorf("missing crop in edits/: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "undated/epoch-resets/old.jpg")); err != nil {
		t.Errorf("missing undated epoch-reset file: %v", err)
	}

	// Incremental add from a new drive: one already-known file (by SHA) + one brand-new file.
	newDrive := filepath.Join(tmp, "newdrive")
	writeTestJPEG(t, filepath.Join(newDrive, "2012/08/brand_new.jpg"), 99)
	// Also test adding a file whose SHA matches existing organized catalog.
	addStats, err := AddFromSource(AddOptions{
		SrcRoot:      newDrive,
		DestRoot:     dest,
		IncludeEdits: true,
		Workers:      2,
	})
	if err != nil {
		t.Fatalf("AddFromSource failed: %v", err)
	}
	if addStats.CopiedMasters != 1 {
		t.Errorf("CopiedMasters = %d, want 1", addStats.CopiedMasters)
	}
	if _, err := os.Stat(filepath.Join(dest, "2012/08/brand_new.jpg")); err != nil {
		t.Errorf("missing newly added file: %v", err)
	}

	// Re-running AddFromSource on the same newDrive should skip it as already known!
	addStats2, err := AddFromSource(AddOptions{
		SrcRoot:      newDrive,
		DestRoot:     dest,
		IncludeEdits: true,
		Workers:      2,
	})
	if err != nil {
		t.Fatalf("second AddFromSource failed: %v", err)
	}
	if addStats2.CopiedMasters != 0 || addStats2.SkippedKnown != 1 {
		t.Errorf("expected 0 copied and 1 skipped_known on second run, got %+v", addStats2)
	}
}
