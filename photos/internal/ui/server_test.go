package ui

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func createTestJPEG(t *testing.T, path string, w, h int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 2), G: uint8(y * 2), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestServerEndToEndFlow(t *testing.T) {
	tmp := t.TempDir()
	libRoot := filepath.Join(tmp, "organized")
	origRoot := filepath.Join(tmp, "originals")
	cacheDir := filepath.Join(tmp, "cache")

	rel := "2024/06/IMG_0100.JPG"
	createTestJPEG(t, filepath.Join(libRoot, filepath.FromSlash(rel)), 160, 100)

	srv := NewServer(Options{
		LibraryRoot:   libRoot,
		OriginalsRoot: origRoot,
		CacheDir:      cacheDir,
		NoOpen:        true,
	})
	count, _, err := srv.Lib.Scan()
	if err != nil || count != 1 {
		t.Fatalf("Scan = (%d, %v), want (1, nil)", count, err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. GET /api/photos
	resp, err := http.Get(ts.URL + "/api/photos")
	if err != nil {
		t.Fatal(err)
	}
	var listResp struct {
		Count  int         `json:"count"`
		Photos []PhotoItem `json:"photos"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&listResp); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if listResp.Count != 1 || listResp.Photos[0].Width != 160 || listResp.Photos[0].Height != 100 {
		t.Fatalf("unexpected initial photos response: %+v", listResp)
	}

	// 2. POST /api/rotate (lossless 90 CW -> dimensions swap to 100x160, NO original created!)
	rotBody, _ := json.Marshal(map[string]any{
		"paths":   []string{rel},
		"degrees": 90,
	})
	resp, err = http.Post(ts.URL+"/api/rotate", "application/json", bytes.NewReader(rotBody))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rotate status = %d", resp.StatusCode)
	}
	var rotResp struct {
		Updated []PhotoItem `json:"updated"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&rotResp)
	resp.Body.Close()
	if len(rotResp.Updated) != 1 || rotResp.Updated[0].Width != 100 || rotResp.Updated[0].Height != 160 {
		t.Fatalf("expected rotated dimensions 100x160, got %+v", rotResp.Updated)
	}
	if rotResp.Updated[0].HasOriginal {
		t.Fatal("lossless 90 rotation should NOT create an original backup")
	}

	// 3. POST /api/metadata (rating=4, tags=["Album|Summer 2024", "Beach"], comment="Sunny afternoon")
	metaBody, _ := json.Marshal(map[string]any{
		"paths":       []string{rel},
		"rating":      4,
		"description": "Sunny afternoon",
		"addTags":     []string{"Album|Summer 2024", "Beach"},
	})
	resp, err = http.Post(ts.URL+"/api/metadata", "application/json", bytes.NewReader(metaBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("metadata failed: status=%d err=%v", resp.StatusCode, err)
	}
	var metaResp struct {
		Updated []PhotoItem `json:"updated"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&metaResp)
	resp.Body.Close()
	gotMeta := metaResp.Updated[0]
	if gotMeta.Rating != 4 || gotMeta.Description != "Sunny afternoon" {
		t.Fatalf("unexpected metadata: %+v", gotMeta)
	}
	if !reflect.DeepEqual(gotMeta.Tags, []string{"Album|Summer 2024", "Beach"}) {
		t.Fatalf("unexpected tags: %v", gotMeta.Tags)
	}

	// 4. POST /api/edit (crop to 50% width x 50% height of 100x160 -> 50x80, creates backup in originals/)
	editBody, _ := json.Marshal(map[string]any{
		"path":       rel,
		"source":     "current",
		"angleDeg":   0,
		"crop":       map[string]float64{"x": 0.25, "y": 0.25, "w": 0.5, "h": 0.5},
		"brightness": 0.1,
		"curve":      [][2]float64{{0, 0}, {0.5, 0.55}, {1, 1}},
	})
	resp, err = http.Post(ts.URL+"/api/edit", "application/json", bytes.NewReader(editBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("edit failed: status=%d err=%v", resp.StatusCode, err)
	}
	var editResp struct {
		Item PhotoItem `json:"item"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&editResp)
	resp.Body.Close()
	if !editResp.Item.HasOriginal {
		t.Fatal("expected HasOriginal=true after crop edit")
	}
	if editResp.Item.Width != 50 || editResp.Item.Height != 80 {
		t.Fatalf("edited size = %dx%d, want 50x80", editResp.Item.Width, editResp.Item.Height)
	}
	if editResp.Item.OrigWidth != 100 || editResp.Item.OrigHeight != 160 {
		t.Fatalf("orig size = %dx%d, want 100x160", editResp.Item.OrigWidth, editResp.Item.OrigHeight)
	}

	// 5. GET /api/thumb for both current and source=orig
	for _, src := range []string{"current", "orig"} {
		tResp, tErr := http.Get(ts.URL + "/api/thumb?path=" + rel + "&size=120&source=" + src)
		if tErr != nil || tResp.StatusCode != http.StatusOK {
			t.Fatalf("thumb(%s) failed: status=%v err=%v", src, tResp.StatusCode, tErr)
		}
		tImg, decErr := jpeg.Decode(tResp.Body)
		tResp.Body.Close()
		if decErr != nil || tImg.Bounds().Dx() <= 0 {
			t.Fatalf("thumb(%s) decode failed: %v", src, decErr)
		}
	}

	// 6. POST /api/edit with source="original" allows re-cropping wider from the 100x160 original!
	reEditBody, _ := json.Marshal(map[string]any{
		"path":   rel,
		"source": "original",
		"crop":   map[string]float64{"x": 0.1, "y": 0.1, "w": 0.8, "h": 0.8},
	})
	resp, err = http.Post(ts.URL+"/api/edit", "application/json", bytes.NewReader(reEditBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("re-edit from original failed: %v", err)
	}
	_ = json.NewDecoder(resp.Body).Decode(&editResp)
	resp.Body.Close()
	if editResp.Item.Width != 80 || editResp.Item.Height != 128 {
		t.Fatalf("re-edited size from original = %dx%d, want 80x128", editResp.Item.Width, editResp.Item.Height)
	}

	// 7. POST /api/revert restores 100x160 original and removes backup!
	revBody, _ := json.Marshal(map[string]any{"paths": []string{rel}})
	resp, err = http.Post(ts.URL+"/api/revert", "application/json", bytes.NewReader(revBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("revert failed: %v", err)
	}
	var revResp struct {
		Updated []PhotoItem `json:"updated"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&revResp)
	resp.Body.Close()
	if revResp.Updated[0].HasOriginal {
		t.Fatal("expected HasOriginal=false after revert")
	}
	if revResp.Updated[0].Width != 100 || revResp.Updated[0].Height != 160 {
		t.Fatalf("reverted size = %dx%d, want 100x160", revResp.Updated[0].Width, revResp.Updated[0].Height)
	}
}

func TestMisnamedPNGWithDarktableImportDateXMP(t *testing.T) {
	tmp := t.TempDir()
	libRoot := filepath.Join(tmp, "organized")
	origRoot := filepath.Join(tmp, "originals")
	cacheDir := filepath.Join(tmp, "cache")

	rel := "2023/02/20230216_131127_322-WARDROBE.jpg"
	abs := filepath.Join(libRoot, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}

	// Write actual PNG bytes into a .jpg filename (reproducing Google Photos / Android Wardrobe export).
	img := image.NewNRGBA(image.Rect(0, 0, 64, 48))
	img.SetNRGBA(10, 10, color.NRGBA{R: 200, G: 100, B: 50, A: 255})
	var pbuf bytes.Buffer
	if err := png.Encode(&pbuf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, pbuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	// Write darktable sidecar where darktable synthesized exif:DateTimeOriginal from file import mtime (2026).
	xmpContent := `<?xml version="1.0" encoding="UTF-8"?>
<x:xmpmeta xmlns:x="adobe:ns:meta/">
 <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
  <rdf:Description rdf:about=""
    xmlns:exif="http://ns.adobe.com/exif/1.0/"
    exif:DateTimeOriginal="2026:11:30 15:55:02.000">
  </rdf:Description>
 </rdf:RDF>
</x:xmpmeta>`
	if err := os.WriteFile(abs+".xmp", []byte(xmpContent), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Options{
		LibraryRoot:   libRoot,
		OriginalsRoot: origRoot,
		CacheDir:      cacheDir,
		NoOpen:        true,
	})
	if _, _, err := srv.Lib.Scan(); err != nil {
		t.Fatal(err)
	}

	item, ok := srv.Lib.Get(rel)
	if !ok {
		t.Fatalf("photo %s not indexed", rel)
	}
	if item.Width != 64 || item.Height != 48 {
		t.Errorf("misnamed PNG dimensions = %dx%d, want 64x48", item.Width, item.Height)
	}
	if item.Date != "2023-02-16 13:11:27" || item.YearMonth != "2023-02" {
		t.Errorf("date = %q (ym=%q), want 2023-02-16 13:11:27 (2023-02)", item.Date, item.YearMonth)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/thumb?path=" + rel + "&size=120")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("thumb status for PNG-named-.jpg = %d, want 200", resp.StatusCode)
	}
	dec, err := jpeg.Decode(resp.Body)
	if err != nil || dec.Bounds().Dx() != 64 {
		t.Fatalf("decoded thumb err=%v bounds=%v", err, dec.Bounds())
	}
}

func TestTrashUndoTriageAIAndGPS(t *testing.T) {
	tmp := t.TempDir()
	libRoot := filepath.Join(tmp, "organized")
	origRoot := filepath.Join(tmp, "originals")
	trashRoot := filepath.Join(tmp, "trash")
	cacheDir := filepath.Join(tmp, "cache")

	rel := "2022/09/IMG_0777.JPG"
	abs := filepath.Join(libRoot, filepath.FromSlash(rel))
	createTestJPEG(t, abs, 120, 90)

	// Darktable auto-1-star sidecar with GPS
	xmpStr := `<?xml version="1.0" encoding="UTF-8"?>
<x:xmpmeta xmlns:x="adobe:ns:meta/">
 <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
  <rdf:Description rdf:about=""
    xmlns:exif="http://ns.adobe.com/exif/1.0/"
    xmlns:xmp="http://ns.adobe.com/xap/1.0/"
    xmlns:darktable="http://darktable.sf.net/"
    xmp:Rating="1"
    exif:GPSLatitude="43,27.7620N"
    exif:GPSLongitude="80,35.5020W"
    darktable:import_timestamp="63931595729884049">
  </rdf:Description>
 </rdf:RDF>
</x:xmpmeta>`
	if err := os.WriteFile(abs+".xmp", []byte(xmpStr), 0o644); err != nil {
		t.Fatal(err)
	}

	// Write triage.tsv with AI tags and AI scene summary
	triageTSV := "rel_path\tcategory\tfocus\trotation_needed\tquality\tsharpness_var\ttags\treason\n" +
		rel + "\tphoto\tsharp\t0\t4\t512.3\tAI|Focus|Sharp,AI|Highlight\tA wooden sailboat anchored in a turquoise bay.\n"
	if err := os.WriteFile(filepath.Join(libRoot, "triage.tsv"), []byte(triageTSV), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Options{
		LibraryRoot:   libRoot,
		OriginalsRoot: origRoot,
		TrashRoot:     trashRoot,
		CacheDir:      cacheDir,
		NoOpen:        true,
	})
	if _, _, err := srv.Lib.Scan(); err != nil {
		t.Fatal(err)
	}

	it, ok := srv.Lib.Get(rel)
	if !ok {
		t.Fatal("expected photo indexed")
	}
	if it.Rating != 0 {
		t.Errorf("expected darktable auto-1-star to be unstarred (0), got %d", it.Rating)
	}
	if !it.HasGPS || it.Lat < 43.46 || it.Lon > -80.59 {
		t.Errorf("expected GPS parsed, got HasGPS=%v (%f, %f)", it.HasGPS, it.Lat, it.Lon)
	}
	if it.AISummary != "A wooden sailboat anchored in a turquoise bay." {
		t.Errorf("unexpected AISummary: %q", it.AISummary)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Explicitly rating 1 star in UI must persist as Rating=1!
	oneBody, _ := json.Marshal(map[string]any{"paths": []string{rel}, "rating": 1})
	resp, err := http.Post(ts.URL+"/api/metadata", "application/json", bytes.NewReader(oneBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("rate 1 failed: %v", err)
	}
	resp.Body.Close()
	if it2, _ := srv.Lib.Get(rel); it2.Rating != 1 {
		t.Fatalf("expected explicit 1-star to stick as 1, got %d", it2.Rating)
	}

	// Trash via POST /api/trash
	trBody, _ := json.Marshal(map[string]any{"paths": []string{rel}})
	resp, err = http.Post(ts.URL+"/api/trash", "application/json", bytes.NewReader(trBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("trash failed: status=%v err=%v", resp.StatusCode, err)
	}
	var trResp struct {
		TrashCount int `json:"trashCount"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&trResp)
	resp.Body.Close()
	if trResp.TrashCount != 1 {
		t.Fatalf("TrashCount = %d, want 1", trResp.TrashCount)
	}
	if _, stillThere := srv.Lib.Get(rel); stillThere {
		t.Fatal("expected photo removed from library index after trash")
	}

	// Undo via POST /api/untrash
	resp, err = http.Post(ts.URL+"/api/untrash", "application/json", bytes.NewReader(trBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("untrash failed: status=%v err=%v", resp.StatusCode, err)
	}
	var unResp struct {
		Restored   []PhotoItem `json:"restored"`
		TrashCount int         `json:"trashCount"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&unResp)
	resp.Body.Close()
	if unResp.TrashCount != 0 || len(unResp.Restored) != 1 {
		t.Fatalf("unexpected untrash response: %+v", unResp)
	}
	if unResp.Restored[0].Rating != 1 || unResp.Restored[0].AISummary == "" {
		t.Fatalf("restored item lost rating or AI summary: %+v", unResp.Restored[0])
	}
}
