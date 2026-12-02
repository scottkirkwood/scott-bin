package triage

import (
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTagsForResult(t *testing.T) {
	cases := []struct {
		name string
		res  Result
		want []string
	}{
		{
			name: "parking_delete",
			res:  Result{Category: "parking", Focus: "sharp", Quality: 2},
			want: []string{"AI|Category|Parking", "AI|Action|Delete", "AI|Focus|Sharp", "AI|Quality|2"},
		},
		{
			name: "info_not_delete_even_if_soft",
			res:  Result{Category: "info", Focus: "blurry", Quality: 2},
			want: []string{"AI|Category|Info", "AI|Focus|Blurry", "AI|Quality|2"},
		},
		{
			name: "highlight_and_rotate",
			res:  Result{Category: "photo", Focus: "sharp", RotationNeeded: 90, Quality: 5},
			want: []string{"AI|Focus|Sharp", "AI|Rotate|90", "AI|Quality|5", "AI|Highlight"},
		},
	}

	for _, tc := range cases {
		got := strings.Join(TagsForResult(tc.res), ",")
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: got %q, missing %q", tc.name, got, w)
			}
		}
	}
}

func TestTriageRunMockOllamaAndResume(t *testing.T) {
	tmp := t.TempDir()
	imgPath := filepath.Join(tmp, "2020/01/receipt.jpg")
	if err := os.MkdirAll(filepath.Dir(imgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	img.Set(10, 10, color.RGBA{R: 255, A: 255})
	f, err := os.Create(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = jpeg.Encode(f, img, nil)
	f.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"message": map[string]any{
				"content": `{"category":"info","focus":"sharp","rotation_needed":0,"quality":3,"reason":"utility bill document"}`,
			},
		})
	}))
	defer srv.Close()

	outTSV := filepath.Join(tmp, "triage.tsv")
	st, err := Run(Options{
		Root:      tmp,
		OutTSV:    outTSV,
		OllamaURL: srv.URL,
		Model:     "test",
		WriteXMP:  true,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if st.Processed != 1 || st.InfoFlag != 1 {
		t.Fatalf("unexpected stats: %+v", st)
	}

	xmpBytes, err := os.ReadFile(imgPath + ".xmp")
	if err != nil {
		t.Fatalf("missing xmp: %v", err)
	}
	if !strings.Contains(string(xmpBytes), "AI|Category|Info") {
		t.Errorf("XMP missing AI|Category|Info:\n%s", string(xmpBytes))
	}

	// Second run should resume and skip the already-triaged file.
	st2, err := Run(Options{
		Root:      tmp,
		OutTSV:    outTSV,
		OllamaURL: srv.URL,
		Model:     "test",
		WriteXMP:  true,
	})
	if err != nil {
		t.Fatalf("second Run failed: %v", err)
	}
	if st2.Processed != 0 || st2.SkippedDone != 1 {
		t.Errorf("expected resume skip, got %+v", st2)
	}
}
