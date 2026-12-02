package xmp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMergeFileIdempotent(t *testing.T) {
	tmp := t.TempDir()
	xmpPath := filepath.Join(tmp, "test.jpg.xmp")

	m := Metadata{
		Tags:        []string{"Album|Belo Natal 2023", "People|Heidi"},
		Description: "Dinner & drinks",
		Rating:      5,
		HasGPS:      true,
		Lat:         43.4627,
		Lon:         -80.5917,
	}

	changed, err := MergeFile(xmpPath, m)
	if err != nil || !changed {
		t.Fatalf("first MergeFile failed: changed=%v err=%v", changed, err)
	}

	data, err := os.ReadFile(xmpPath)
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	for _, want := range []string{
		`xmp:Rating="5"`,
		`exif:GPSLatitude="43,27.7620N"`,
		`exif:GPSLongitude="80,35.5020W"`,
		`<rdf:li>Album|Belo Natal 2023</rdf:li>`,
		`<rdf:li>Belo Natal 2023</rdf:li>`,
		`<rdf:li>People|Heidi</rdf:li>`,
		`Dinner &amp; drinks`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("XMP missing %q:\n%s", want, s)
		}
	}

	// Second merge of the exact same data should be a no-op (idempotent).
	changed2, err := MergeFile(xmpPath, m)
	if err != nil || changed2 {
		t.Fatalf("expected second MergeFile to be no-op, got changed=%v err=%v", changed2, err)
	}
}
