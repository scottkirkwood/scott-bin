package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseLSDVD(t *testing.T) {
	sample := `Disc Title: THE_MATRIX
Title: 01, Length: 02:16:18.000 Chapters: 38, Cells: 39, Audio streams: 03, Subpictures: 05
Title: 02, Length: 00:01:12.000 Chapters: 01, Cells: 01, Audio streams: 01, Subpictures: 00
Longest track: 01
`
	info, err := parseLSDVD(sample)
	if err != nil {
		t.Fatalf("parseLSDVD failed: %v", err)
	}
	if info.DiscTitle != "THE_MATRIX" {
		t.Errorf("DiscTitle = %q, want THE_MATRIX", info.DiscTitle)
	}
	if info.LongestTrack != 1 {
		t.Errorf("LongestTrack = %d, want 1", info.LongestTrack)
	}

	// Fallback when "Longest track:" line is absent.
	noLongest := `Disc Title: MY_MOVIE
Title: 01, Length: 00:05:00.000 Chapters: 01
Title: 04, Length: 01:42:10.000 Chapters: 20
`
	info2, err := parseLSDVD(noLongest)
	if err != nil {
		t.Fatalf("parseLSDVD fallback failed: %v", err)
	}
	if info2.LongestTrack != 4 {
		t.Errorf("fallback LongestTrack = %d, want 4", info2.LongestTrack)
	}
}

func TestCleanMovieTitle(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"THE_MATRIX", "The Matrix"},
		{"unknown", ""},
		{"  toy_story_2 ", "Toy Story 2"},
	}
	for _, tc := range cases {
		if got := cleanMovieTitle(tc.in); got != tc.want {
			t.Errorf("cleanMovieTitle(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFindAndApplyDuplicates(t *testing.T) {
	musicDir := t.TempDir()

	albumDir := filepath.Join(musicDir, "Michael Jackson", "Bad")
	if err := os.MkdirAll(albumDir, 0755); err != nil {
		t.Fatal(err)
	}
	flacPath := filepath.Join(albumDir, "07 - Smooth Criminal.flac")
	if err := os.WriteFile(flacPath, []byte("flac-data"), 0644); err != nil {
		t.Fatal(err)
	}

	// Duplicate 1: loose mp3 in same artist directory.
	dup1 := filepath.Join(musicDir, "Michael Jackson", "Michael Jackson - Smooth Criminal.mp3")
	if err := os.WriteFile(dup1, []byte("mp3-data"), 0644); err != nil {
		t.Fatal(err)
	}
	// Duplicate 2: loose mp3 with artist in filename inside another folder.
	loungeDir := filepath.Join(musicDir, "Favorites")
	if err := os.MkdirAll(loungeDir, 0755); err != nil {
		t.Fatal(err)
	}
	dup2 := filepath.Join(loungeDir, "Michael Jackson - Smooth Criminal (Radio Edit).mp3")
	if err := os.WriteFile(dup2, []byte("mp3-data-2"), 0644); err != nil {
		t.Fatal(err)
	}
	// Unrelated file that must not be touched.
	keep := filepath.Join(musicDir, "Michael Jackson", "Michael Jackson - Beat It.mp3")
	if err := os.WriteFile(keep, []byte("beat-it"), 0644); err != nil {
		t.Fatal(err)
	}

	// Playlist referencing dup1.
	m3uPath := filepath.Join(musicDir, "mix.m3u")
	if err := os.WriteFile(m3uPath, []byte("#EXTM3U\nMichael Jackson/Michael Jackson - Smooth Criminal.mp3\n"), 0644); err != nil {
		t.Fatal(err)
	}

	matches, err := findDuplicates(musicDir, []string{albumDir})
	if err != nil {
		t.Fatalf("findDuplicates failed: %v", err)
	}
	if len(matches) != 2 {
		t.Fatalf("got %d matches, want 2: %+v", len(matches), matches)
	}

	if err := applyDuplicateLinks(musicDir, matches); err != nil {
		t.Fatalf("applyDuplicateLinks failed: %v", err)
	}

	if _, err := os.Stat(dup1); !os.IsNotExist(err) {
		t.Errorf("expected %s to be removed", dup1)
	}
	if _, err := os.Stat(dup2); !os.IsNotExist(err) {
		t.Errorf("expected %s to be removed", dup2)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("expected %s to remain untouched: %v", keep, err)
	}

	// Verify symlinks exist and resolve to the FLAC file.
	for _, dir := range []string{filepath.Join(musicDir, "Michael Jackson"), loungeDir} {
		linkPath := filepath.Join(dir, "07 - Smooth Criminal.flac")
		fi, err := os.Lstat(linkPath)
		if err != nil {
			t.Fatalf("missing symlink %s: %v", linkPath, err)
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s is not a symlink", linkPath)
		}
		data, err := os.ReadFile(linkPath)
		if err != nil || string(data) != "flac-data" {
			t.Errorf("reading symlink %s got (%q, %v), want flac-data", linkPath, string(data), err)
		}
	}

	// Verify playlist updated.
	m3uBytes, err := os.ReadFile(m3uPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(m3uBytes), "Michael Jackson/07 - Smooth Criminal.flac") {
		t.Errorf("playlist not updated: %s", string(m3uBytes))
	}
}

func TestShellJoin(t *testing.T) {
	got := shellJoin([]string{"HandBrakeCLI", "--preset", "HQ 480p30 Surround", "-o", "/tmp/It's Good.mkv"})
	want := `'HandBrakeCLI' '--preset' 'HQ 480p30 Surround' '-o' '/tmp/It'\''s Good.mkv'`
	if got != want {
		t.Errorf("shellJoin = %q, want %q", got, want)
	}
}

func TestLineFilterWriter(t *testing.T) {
	var out strings.Builder
	w := newLineFilterWriter(&out, []string{"decavsub: track", "dvd: Skipping multi-angle cells"})
	input := "[16:12:35] [warning] decavsub: track 0, invalid PTS\n" +
		"ERROR: something real failed\n" +
		"[16:09:27] dvd: Skipping multi-angle cells 18-19\n"
	if _, err := w.Write([]byte(input)); err != nil {
		t.Fatal(err)
	}
	if out.String() != "ERROR: something real failed\n" {
		t.Errorf("got %q, want only ERROR line", out.String())
	}
}

func TestWriteMovieNoteAndHistory(t *testing.T) {
	dir := t.TempDir()
	notePath := filepath.Join(dir, "Spirited Away.md")
	ts := mustParseTime(t, "2026-12-07T16:40:00-05:00")
	if err := writeMovieNote(notePath, "Spirited Away", 1, "HQ 480p30 Surround", true, ts); err != nil {
		t.Fatalf("writeMovieNote failed: %v", err)
	}
	noteBytes, err := os.ReadFile(notePath)
	if err != nil {
		t.Fatal(err)
	}
	note := string(noteBytes)
	for _, want := range []string{"# Spirited Away", "2026-12-07", "Track 1", "HQ 480p30 Surround", "--no-dvdnav"} {
		if !strings.Contains(note, want) {
			t.Errorf("note missing %q:\n%s", want, note)
		}
	}

	histPath := filepath.Join(dir, "sub", "ripped-history.tsv")
	if err := appendHistory(histPath, "cd", "The Cult / Love", "/home/scott/Music/The Cult/Love", "flac"); err != nil {
		t.Fatalf("appendHistory cd failed: %v", err)
	}
	if err := appendHistory(histPath, "dvd", "Spirited Away", "/home/scott/Videos/movies/Spirited Away/Spirited Away.mkv", "preset=\"HQ 480p30 Surround\""); err != nil {
		t.Fatalf("appendHistory dvd failed: %v", err)
	}
	histBytes, err := os.ReadFile(histPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(histBytes)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 TSV lines (header + 2 rows), got %d:\n%s", len(lines), string(histBytes))
	}
	if lines[0] != "timestamp\ttype\ttitle\tdestination\tdetails" {
		t.Errorf("unexpected header: %q", lines[0])
	}
}

func mustParseTime(t *testing.T, s string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}
