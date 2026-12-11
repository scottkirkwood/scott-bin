package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestParseTopDirs(t *testing.T) {
	input := `{"struct_type":"snapshot","short_id":"89946514"}
{"struct_type":"node","type":"dir","path":"/home/scott/Pictures"}
{"struct_type":"node","type":"file","path":"/home/scott/.bashrc","size":500}
{"struct_type":"node","type":"file","path":"/home/scott/Pictures/a.jpg","size":2000}
{"struct_type":"node","type":"file","path":"/home/scott/Pictures/b.jpg","size":3000}
{"struct_type":"node","type":"file","path":"/home/scott/Videos/m.mkv","size":1000}
`
	stats, err := ParseTopDirs(strings.NewReader(input), "/home/scott", 10)
	if err != nil {
		t.Fatalf("ParseTopDirs failed: %v", err)
	}
	if len(stats) != 2 {
		t.Fatalf("got %d dirs, want 2: %+v", len(stats), stats)
	}
	if stats[0].Name != "Pictures" || stats[0].Bytes != 5000 || stats[0].Files != 2 {
		t.Errorf("stats[0] = %+v, want Pictures 5000/2", stats[0])
	}
	if stats[1].Name != "Videos" || stats[1].Bytes != 1000 || stats[1].Files != 1 {
		t.Errorf("stats[1] = %+v, want Videos 1000/1", stats[1])
	}
}

func TestParseResticprofileShow(t *testing.T) {
	showOut := `
profile local:
    repository:              /mnt/local-backup/restic-repo

    backup:
        source:          /home/scott
        exclude-file:    /home/scott/20p/scott-bin/backup-excludes.txt

    forget:
        keep-daily:    7
        keep-weekly:   4
        prune:         true

schedule backup@local:
    at:                   *-*-* 02:00:00
`
	cfg := ParseResticprofileShow(showOut, "local")
	if cfg == nil {
		t.Fatal("expected non-nil config")
	}
	if cfg.Source != "/home/scott" {
		t.Errorf("Source = %q", cfg.Source)
	}
	if cfg.ScheduleExpr != "*-*-* 02:00:00" {
		t.Errorf("ScheduleExpr = %q", cfg.ScheduleExpr)
	}
	if !strings.Contains(cfg.Retention, "keep-daily: 7") || !strings.Contains(cfg.Retention, "prune: true") {
		t.Errorf("Retention = %q", cfg.Retention)
	}
}

func TestExtractJournalError(t *testing.T) {
	journal := `Starting resticprofile backup for profile brasil-pi
2026/12/11 03:30:35 profile 'brasil-pi': starting 'backup'
subprocess ssh: ssh: connect to host 100.101.227.109 port 22: Connection timed out
Fatal: unable to open repository at sftp:scott@100.101.227.109:/mnt/backup/restic-repo
`
	got := ExtractJournalError(journal, "backup on profile 'brasil-pi': exit status 1")
	if !strings.Contains(got, "Connection timed out") || !strings.Contains(got, "Fatal: unable to open repository") {
		t.Errorf("unexpected error summary:\n%s", got)
	}
	if strings.Contains(got, "Starting resticprofile") {
		t.Errorf("should strip systemd boilerplate:\n%s", got)
	}
}
