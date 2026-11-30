package db

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"photos/internal/catalog"
)

// WriteTSV writes the full catalog (every file, its group, role, hashes, and date analysis) as a TSV text database.
func WriteTSV(path string, groups []catalog.Group) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	w := bufio.NewWriterSize(f, 64*1024)
	fmt.Fprintln(w, strings.Join([]string{
		"group_id",
		"role",
		"match_type",
		"confidence",
		"rel_path",
		"size_bytes",
		"width",
		"height",
		"sha256",
		"dhash",
		"best_date",
		"date_source",
		"date_status",
		"camera",
		"filename_date",
		"path_date",
		"has_xmp",
		"reasons",
	}, "\t"))

	for _, g := range groups {
		for _, e := range g.Entries {
			it := e.Item
			dateStr := ""
			if !it.Date.BestDate.IsZero() {
				dateStr = it.Date.BestDate.Format("2006-01-02 15:04:05")
			}
			cam := strings.TrimSpace(it.Exif.Make + " " + it.Exif.Model)
			dhashStr := ""
			if it.FP.Valid {
				dhashStr = fmt.Sprintf("%016x", it.FP.DHash)
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%.3f\t%s\t%d\t%d\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%t\t%s\n",
				g.ID,
				e.Role,
				e.MatchType,
				e.Confidence,
				sanitizeTSV(it.RelPath),
				it.Size,
				it.Width,
				it.Height,
				it.SHA256,
				dhashStr,
				dateStr,
				it.Date.DateSource,
				it.Date.Status,
				sanitizeTSV(cam),
				it.Date.FilenameDate,
				it.Date.PathDate,
				it.HasXMP,
				sanitizeTSV(e.Reasons),
			)
		}
	}

	return w.Flush()
}

// WriteReport writes a human-readable text database of duplicate groups and suspicious dates.
func WriteReport(path, root string, groups []catalog.Group, stats catalog.Stats) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	w := bufio.NewWriterSize(f, 64*1024)

	fmt.Fprintf(w, "PHOTO DEDUPLICATION & CATALOG REPORT\n")
	fmt.Fprintf(w, "Root: %s\n", root)
	fmt.Fprintf(w, "Scan duration: %s\n", stats.Duration.Round(1e6))
	fmt.Fprintf(w, "--------------------------------------------------------------------------------\n")
	fmt.Fprintf(w, "Total media files scanned : %d (photos: %d, videos: %d, errors: %d)\n",
		stats.TotalFiles, stats.PhotoFiles, stats.VideoFiles, stats.ErrorFiles)
	fmt.Fprintf(w, "Non-media files skipped   : %d\n", stats.SkippedFiles)
	fmt.Fprintf(w, "Unique items (no dupes)   : %d\n", stats.UniqueGroups)
	fmt.Fprintf(w, "Duplicate/variant groups  : %d\n", stats.DuplicateGroups)
	fmt.Fprintf(w, "  Exact SHA-256 dupes     : %d files\n", stats.ExactDupeFiles)
	fmt.Fprintf(w, "  Perceptual/edited dupes : %d files\n", stats.PerceptualEditFile)
	fmt.Fprintf(w, "  Cropped variants        : %d files\n", stats.CropFiles)
	fmt.Fprintf(w, "Reclaimable space         : %s\n", humanBytes(stats.ReclaimableBytes))
	fmt.Fprintf(w, "Suspicious dates          : %d (GoPro possible resets: %d)\n",
		stats.SuspiciousDates, stats.GoProResetDates)
	fmt.Fprintf(w, "================================================================================\n\n")

	for _, g := range groups {
		if len(g.Entries) <= 1 {
			continue
		}
		fmt.Fprintf(w, "=== %s | match=%s | files=%d | reclaimable=%s ===\n",
			g.ID, g.MatchSummary, len(g.Entries), humanBytes(g.ReclaimableBytes))
		for _, e := range g.Entries {
			it := e.Item
			dateStr := "no-date"
			if !it.Date.BestDate.IsZero() {
				dateStr = it.Date.BestDate.Format("2006-01-02 15:04:05")
			}
			cam := strings.TrimSpace(it.Exif.Make + " " + it.Exif.Model)
			if cam == "" {
				cam = "-"
			}
			extra := e.Reasons
			if e.Role != catalog.RoleMaster {
				extra = fmt.Sprintf("%s(conf=%.2f)", e.MatchType, e.Confidence)
			}
			fmt.Fprintf(w, "  [%-6s] %s | %dx%d | %s | %s (%s:%s) | %s | %s\n",
				e.Role,
				it.RelPath,
				it.Width, it.Height,
				humanBytes(it.Size),
				dateStr, it.Date.DateSource, it.Date.Status,
				cam,
				extra,
			)
		}
		fmt.Fprintln(w)
	}

	return w.Flush()
}

func sanitizeTSV(s string) string {
	s = strings.ReplaceAll(s, "\t", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return s
}

func humanBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}
