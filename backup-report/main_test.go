package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseLatestSnapshot(t *testing.T) {
	raw := `[{"short_id":"2607cd3d","id":"2607cd3d1111","time":"2026-12-05T23:58:00Z","summary":{"files_new":10,"files_changed":2,"files_unmodified":100,"total_bytes_processed":488647000}}]`
	snap, err := ParseLatestSnapshot([]byte(raw))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if snap == nil || snap.ShortID != "2607cd3d" {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if snap.Summary == nil || snap.Summary.TotalBytesProcessed != 488647000 {
		t.Fatalf("unexpected summary: %+v", snap.Summary)
	}
}

func TestParseDFBytes(t *testing.T) {
	out := "Filesystem     1B-blocks         Used    Available Use% Mounted on\n/dev/sda1  1967549419520 311385128960 1556164290560  17% /mnt/backup\n"
	total, used, free, err := ParseDFBytes(out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if total != 1967549419520 || used != 311385128960 || free != 1556164290560 {
		t.Fatalf("unexpected df values: %d %d %d", total, used, free)
	}
}

func TestPostReport(t *testing.T) {
	var gotSecret string
	var got BackupReport

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSecret = r.Header.Get("X-Backups-Secret")
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	rep := BackupReport{
		Host:       "nautica",
		Profile:    "local",
		Repo:       "/mnt/local-backup/restic-repo",
		Status:     "ok",
		ReportedAt: time.Now().UTC(),
		Schedule:   "daily",
	}
	if err := postReport(srv.URL, "secret-123", rep); err != nil {
		t.Fatalf("postReport failed: %v", err)
	}
	if gotSecret != "secret-123" || got.Host != "nautica" || got.Profile != "local" {
		t.Fatalf("unexpected server capture: secret=%q got=%+v", gotSecret, got)
	}
}
