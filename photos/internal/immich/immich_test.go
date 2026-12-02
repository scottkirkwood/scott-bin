package immich

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestArchiveInfoPhotos(t *testing.T) {
	tmp := t.TempDir()
	tsv := filepath.Join(tmp, "triage.tsv")
	content := "rel_path\tcategory\tfocus\trotation_needed\tquality\tsharpness_var\ttags\treason\n" +
		"2020/01/dl.jpg\tinfo\tsharp\t0\t3\t100.0\tAI|Category|Info\tdrivers license\n" +
		"2020/01/dog.jpg\tphoto\tsharp\t0\t5\t200.0\tAI|Highlight\tdog\n"
	if err := os.WriteFile(tsv, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	var archivedIDs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/search/metadata" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"assets": map[string]any{
					"items": []map[string]any{
						{"id": "asset-1", "originalPath": "/mnt/organized/2020/01/dl.jpg", "visibility": "timeline"},
					},
				},
			})
			return
		}
		if r.URL.Path == "/api/assets" && r.Method == http.MethodPut {
			var body struct {
				IDs        []string `json:"ids"`
				Visibility string   `json:"visibility"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Visibility == "archive" {
				archivedIDs = append(archivedIDs, body.IDs...)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	st, err := ArchiveInfoPhotos(ArchiveOptions{
		TriageTSV:   tsv,
		ImmichURL:   srv.URL,
		APIKey:      "test-key",
		MountPrefix: "/mnt/organized",
	})
	if err != nil {
		t.Fatalf("ArchiveInfoPhotos failed: %v", err)
	}
	if st.InfoPaths != 1 || st.ArchivedNow != 1 || len(archivedIDs) != 1 || archivedIDs[0] != "asset-1" {
		t.Errorf("unexpected stats: %+v, archivedIDs=%v", st, archivedIDs)
	}
}

func TestSyncAlbums(t *testing.T) {
	tmp := t.TempDir()
	imgDir := filepath.Join(tmp, "2026/08")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(imgDir, "a.jpg"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(imgDir, "a.jpg.xmp"), []byte(`<rdf:li>Album|-Sea- Rock Trial</rdf:li>`), 0o644)

	createdAlbum := ""
	addedToAlbum := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/albums":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/albums":
			var b struct {
				AlbumName string `json:"albumName"`
			}
			_ = json.NewDecoder(r.Body).Decode(&b)
			createdAlbum = b.AlbumName
			_, _ = w.Write([]byte(`{"id":"alb-1"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/search/metadata":
			_, _ = w.Write([]byte(`{"assets":{"items":[{"id":"asset-a","originalPath":"/mnt/organized/2026/08/a.jpg"}]}}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/albums/alb-1/assets":
			addedToAlbum = "alb-1"
			_, _ = w.Write([]byte(`[{"id":"asset-a","success":true}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st, err := SyncAlbums(AlbumOptions{
		OrganizedRoot: tmp,
		ImmichURL:     srv.URL,
		APIKey:        "k",
		MountPrefix:   "/mnt/organized",
	})
	if err != nil {
		t.Fatalf("SyncAlbums failed: %v", err)
	}
	if st.AlbumsFound != 1 || st.AlbumsCreated != 1 || st.AssetsAdded != 1 || createdAlbum != "-Sea- Rock Trial" || addedToAlbum != "alb-1" {
		t.Errorf("unexpected SyncAlbums result: %+v created=%q addedTo=%q", st, createdAlbum, addedToAlbum)
	}
}
