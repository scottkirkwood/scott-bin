package organize

import (
	"bufio"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// SeparateOptions configures moving screenshots or WhatsApp media out of OrganizedRoot.
type SeparateOptions struct {
	OrganizedRoot  string
	ScreenshotsDir string
	WhatsAppDir    string
	DryRun         bool
}

// SeparateStats summarizes moved files.
type SeparateStats struct {
	MovedScreenshots int
	MovedWhatsApp    int
	MovedXMPs        int
	Errors           int
}

var (
	reScreenshotName = regexp.MustCompile(`(?i)^(?:screenshot[_ -]|screen[ _-]?shot[ _-])`)
	reWhatsAppName   = regexp.MustCompile(`(?i)(?:^(?:img|vid)-\d{8}-wa\d+|whatsapp)`)
)

// IsScreenshotName returns true if the filename looks like a screenshot.
func IsScreenshotName(name string) bool {
	return reScreenshotName.MatchString(filepath.Base(name))
}

// IsWhatsAppName returns true if the filename looks like a WhatsApp media file.
func IsWhatsAppName(name string) bool {
	return reWhatsAppName.MatchString(filepath.Base(name))
}

// SeparateMedia moves matching screenshots (by filename or triage category=="screenshot")
// and/or WhatsApp media out of OrganizedRoot into separate directories, updating catalog.tsv and triage.tsv.
func SeparateMedia(opts SeparateOptions) (SeparateStats, error) {
	triageCats := loadTriageCategories(filepath.Join(opts.OrganizedRoot, "triage.tsv"))
	movedRels := make(map[string]bool)
	var stats SeparateStats

	err := filepath.WalkDir(opts.OrganizedRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		lower := strings.ToLower(name)
		// Skip sidecars, databases, binary, readme.
		if strings.HasSuffix(lower, ".xmp") || lower == "catalog.tsv" || lower == "triage.tsv" ||
			lower == "duplicates.txt" || lower == "readme.md" || lower == "photos" {
			return nil
		}

		rel, err := filepath.Rel(opts.OrganizedRoot, p)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)

		var targetRoot string
		isScreenshot := opts.ScreenshotsDir != "" && (IsScreenshotName(name) || triageCats[relSlash] == "screenshot")
		isWhatsApp := opts.WhatsAppDir != "" && IsWhatsAppName(name)

		if isScreenshot {
			targetRoot = opts.ScreenshotsDir
		} else if isWhatsApp {
			targetRoot = opts.WhatsAppDir
		} else {
			return nil
		}

		dst := filepath.Join(targetRoot, rel)
		if !opts.DryRun {
			if err := moveFileWithDirs(p, dst); err != nil {
				stats.Errors++
				return nil
			}
			if _, err := os.Stat(p + ".xmp"); err == nil {
				if err := moveFileWithDirs(p+".xmp", dst+".xmp"); err == nil {
					stats.MovedXMPs++
				}
			}
		}

		movedRels[relSlash] = true
		if isScreenshot {
			stats.MovedScreenshots++
		} else {
			stats.MovedWhatsApp++
		}
		return nil
	})
	if err != nil {
		return stats, err
	}

	if !opts.DryRun && len(movedRels) > 0 {
		_ = pruneTSV(filepath.Join(opts.OrganizedRoot, "catalog.tsv"), movedRels, 4)
		_ = pruneTSV(filepath.Join(opts.OrganizedRoot, "triage.tsv"), movedRels, 0)
	}

	return stats, nil
}

func loadTriageCategories(tsvPath string) map[string]string {
	out := make(map[string]string)
	f, err := os.Open(tsvPath)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "rel_path\t") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) >= 2 {
			out[cols[0]] = cols[1]
		}
	}
	return out
}

func moveFileWithDirs(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// Cross-filesystem fallback: copy + remove.
	if err := copyFileWithDirs(src, dst); err != nil {
		return err
	}
	return os.Remove(src)
}

func pruneTSV(path string, removed map[string]bool, relCol int) error {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var kept []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for i := 0; sc.Scan(); i++ {
		line := sc.Text()
		if i == 0 {
			kept = append(kept, line)
			continue
		}
		cols := strings.Split(line, "\t")
		if relCol < len(cols) && removed[cols[relCol]] {
			continue
		}
		kept = append(kept, line)
	}
	f.Close()
	if err := sc.Err(); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(kept, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
