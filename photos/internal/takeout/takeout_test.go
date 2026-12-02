package takeout

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFindSidecarAndTags(t *testing.T) {
	tmp := t.TempDir()
	albumDir := filepath.Join(tmp, "Takeout", "Google Photos", "Belo Natal 2023")
	if err := os.MkdirAll(albumDir, 0o755); err != nil {
		t.Fatal(err)
	}
	imgPath := filepath.Join(albumDir, "IMG_1234.jpg")
	if err := os.WriteFile(imgPath, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}

	jsonContent := `{
  "title": "IMG_1234.jpg",
  "description": "Christmas dinner",
  "favorited": true,
  "photoTakenTime": { "timestamp": "1703462400" },
  "geoData": { "latitude": -19.9167, "longitude": -43.9345 },
  "people": [{ "name": "Heidi" }, { "name": "Scott" }]
}`
	if err := os.WriteFile(imgPath+".supplemental-metadata.json", []byte(jsonContent), 0o644); err != nil {
		t.Fatal(err)
	}

	m, ok := FindSidecar(imgPath)
	if !ok {
		t.Fatalf("expected FindSidecar to succeed")
	}
	if m.Album != "Belo Natal 2023" {
		t.Errorf("Album = %q, want Belo Natal 2023", m.Album)
	}
	if !m.Favorited || m.Description != "Christmas dinner" || !m.HasGPS {
		t.Errorf("unexpected metadata: %+v", m)
	}
	if m.TakenTime.Year() != 2023 {
		t.Errorf("TakenTime = %v, want 2023", m.TakenTime)
	}
	tags := m.Tags()
	if len(tags) != 3 {
		t.Errorf("Tags = %v, want 3 tags", tags)
	}
}
