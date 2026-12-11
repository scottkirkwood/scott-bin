package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var audioExts = map[string]bool{
	".mp3":  true,
	".m4a":  true,
	".ogg":  true,
	".wav":  true,
	".flac": true,
	".wma":  true,
	".aac":  true,
	".opus": true,
}

var (
	reParens      = regexp.MustCompile(`\([^)]*\)|\[[^\]]*\]`)
	reTrackPrefix = regexp.MustCompile(`^\s*\d{1,3}\s*[-._]+\s*`)
	reNonAlnum    = regexp.MustCompile(`[^a-z0-9]+`)
)

// DuplicateMatch represents an existing audio file that duplicates a newly ripped FLAC track.
type DuplicateMatch struct {
	ExistingPath string
	NewFlacPath  string
	LinkPath     string
	RelTarget    string
}

// normalizeText lowercases and collapses non-alphanumeric sequences to single spaces.
func normalizeText(s string) string {
	s = strings.ToLower(s)
	s = reParens.ReplaceAllString(s, " ")
	s = reNonAlnum.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

// extractTrackTitle strips track number prefix and file extension from a ripped track filename.
func extractTrackTitle(filename string) string {
	base := strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename))
	base = reTrackPrefix.ReplaceAllString(base, "")
	return normalizeText(base)
}

// normalizeCandidateStem strips artist prefix (if present) and track prefixes from an existing audio filename.
func normalizeCandidateStem(filename, artist string) (artistMatched bool, title string) {
	stem := strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename))
	normArtist := normalizeText(artist)

	// Handle patterns like "Artist - Album - 14 - Title" or "Artist -- Title" or "Artist - Title".
	parts := regexp.MustCompile(`\s+-{1,2}\s+`).Split(stem, -1)
	if len(parts) >= 2 && normArtist != "" && normalizeText(parts[0]) == normArtist {
		artistMatched = true
		last := parts[len(parts)-1]
		last = reTrackPrefix.ReplaceAllString(last, "")
		return true, normalizeText(last)
	}

	stem = reTrackPrefix.ReplaceAllString(stem, "")
	return false, normalizeText(stem)
}

// findDuplicates scans musicDir for existing audio files that match tracks in albumDirs.
func findDuplicates(musicDir string, albumDirs []string) ([]DuplicateMatch, error) {
	type trackInfo struct {
		path      string
		albumDir  string
		artist    string
		normTitle string
	}

	skipDirs := make(map[string]bool)
	var tracks []trackInfo
	for _, albumDir := range albumDirs {
		absAlbum, err := filepath.Abs(albumDir)
		if err != nil {
			return nil, err
		}
		skipDirs[absAlbum] = true

		artist := filepath.Base(filepath.Dir(absAlbum))
		entries, err := os.ReadDir(absAlbum)
		if err != nil {
			return nil, fmt.Errorf("read album dir %s: %w", absAlbum, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || strings.ToLower(filepath.Ext(entry.Name())) != ".flac" {
				continue
			}
			normTitle := extractTrackTitle(entry.Name())
			if normTitle == "" {
				continue
			}
			tracks = append(tracks, trackInfo{
				path:      filepath.Join(absAlbum, entry.Name()),
				albumDir:  absAlbum,
				artist:    artist,
				normTitle: normTitle,
			})
		}
	}

	if len(tracks) == 0 {
		return nil, nil
	}

	absMusic, err := filepath.Abs(musicDir)
	if err != nil {
		return nil, err
	}

	var matches []DuplicateMatch
	seen := make(map[string]bool)

	err = filepath.WalkDir(absMusic, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if skipDirs[path] {
				return filepath.SkipDir
			}
			return nil
		}
		// Skip symlinks so we don't re-link already-linked files.
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if !audioExts[ext] {
			return nil
		}

		parentArtist := normalizeText(filepath.Base(filepath.Dir(path)))
		for _, tr := range tracks {
			normArtist := normalizeText(tr.artist)
			sameArtistDir := normArtist != "" && parentArtist == normArtist
			artistInName, candTitle := normalizeCandidateStem(d.Name(), tr.artist)

			if candTitle != tr.normTitle {
				continue
			}
			if !sameArtistDir && !artistInName {
				continue
			}
			if seen[path] {
				continue
			}
			seen[path] = true

			linkPath := filepath.Join(filepath.Dir(path), filepath.Base(tr.path))
			relTarget, err := filepath.Rel(filepath.Dir(path), tr.path)
			if err != nil {
				return err
			}
			matches = append(matches, DuplicateMatch{
				ExistingPath: path,
				NewFlacPath:  tr.path,
				LinkPath:     linkPath,
				RelTarget:    relTarget,
			})
			break
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return matches, nil
}

// applyDuplicateLinks replaces each matched duplicate file with a relative symlink to the new FLAC
// and updates any .m3u playlists in musicDir that reference the removed filename.
func applyDuplicateLinks(musicDir string, matches []DuplicateMatch) error {
	if len(matches) == 0 {
		return nil
	}

	replacements := make(map[string]string)
	for _, m := range matches {
		if err := os.Remove(m.ExistingPath); err != nil {
			return fmt.Errorf("remove duplicate %s: %w", m.ExistingPath, err)
		}
		if err := os.Symlink(m.RelTarget, m.LinkPath); err != nil {
			return fmt.Errorf("symlink %s -> %s: %w", m.LinkPath, m.RelTarget, err)
		}
		replacements[filepath.Base(m.ExistingPath)] = filepath.Base(m.LinkPath)
		if relOld, err := filepath.Rel(musicDir, m.ExistingPath); err == nil {
			if relNew, err := filepath.Rel(musicDir, m.LinkPath); err == nil {
				replacements[relOld] = relNew
			}
		}
	}

	return updateM3UPlaylists(musicDir, replacements)
}

func updateM3UPlaylists(musicDir string, replacements map[string]string) error {
	return filepath.WalkDir(musicDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || strings.ToLower(filepath.Ext(d.Name())) != ".m3u" {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		var lines []string
		changed := false
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := sc.Text()
			trimmed := strings.TrimSpace(line)
			if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
				if next, ok := replacements[trimmed]; ok {
					line = next
					changed = true
				} else if next, ok := replacements[filepath.Base(trimmed)]; ok {
					dir := filepath.Dir(trimmed)
					if dir == "." {
						line = next
					} else {
						line = filepath.Join(dir, next)
					}
					changed = true
				}
			}
			lines = append(lines, line)
		}
		if err := sc.Err(); err != nil {
			f.Close()
			return err
		}
		f.Close()

		if !changed {
			return nil
		}
		return os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0644)
	})
}
