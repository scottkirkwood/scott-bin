package organize

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"photos/internal/catalog"
	"photos/internal/imghash"
	"photos/internal/takeout"
	"photos/internal/xmp"
)

// CatalogRow represents a row in catalog.tsv.
type CatalogRow struct {
	GroupID      string
	Role         string
	MatchType    string
	Confidence   float64
	RelPath      string
	SizeBytes    int64
	Width        int
	Height       int
	SHA256       string
	DHash        string
	BestDate     string
	DateSource   string
	DateStatus   string
	Camera       string
	FilenameDate string
	PathDate     string
	HasXMP       bool
	Reasons      string
}

// OrganizeOptions configures building the organized library from catalog.tsv.
type OrganizeOptions struct {
	CatalogPath string
	SrcRoot     string
	DestRoot    string
	DryRun      bool
	IncludeEdits bool
}

// OrganizeStats summarizes an organize or add run.
type OrganizeStats struct {
	CopiedMasters int
	CopiedEdits   int
	CopiedXMPs    int
	MergedXMPs    int
	SkippedDupes  int
	SkippedKnown  int
	Collisions    int
	MtimesSet     int
	TotalBytes    int64
	Errors        int
}

var videoExts = map[string]bool{
	".avi": true, ".mov": true, ".mpg": true, ".mp4": true, ".vob": true, ".dv": true,
}

// ReadCatalogTSV reads all rows from a catalog.tsv file.
func ReadCatalogTSV(path string) ([]CatalogRow, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var rows []CatalogRow
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := sc.Text()
		if lineNo == 1 && strings.HasPrefix(line, "group_id\t") {
			continue
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) < 17 {
			continue
		}
		conf, _ := strconv.ParseFloat(cols[3], 64)
		sz, _ := strconv.ParseInt(cols[5], 10, 64)
		w, _ := strconv.Atoi(cols[6])
		h, _ := strconv.Atoi(cols[7])
		hasXMP := cols[16] == "true"
		reasons := ""
		if len(cols) > 17 {
			reasons = cols[17]
		}
		rows = append(rows, CatalogRow{
			GroupID:      cols[0],
			Role:         cols[1],
			MatchType:    cols[2],
			Confidence:   conf,
			RelPath:      cols[4],
			SizeBytes:    sz,
			Width:        w,
			Height:       h,
			SHA256:       cols[8],
			DHash:        cols[9],
			BestDate:     cols[10],
			DateSource:   cols[11],
			DateStatus:   cols[12],
			Camera:       cols[13],
			FilenameDate: cols[14],
			PathDate:     cols[15],
			HasXMP:       hasXMP,
			Reasons:      reasons,
		})
	}
	return rows, sc.Err()
}

// BuildFromCatalog copies MASTER, UNIQUE, and optionally EDITED/CROP items from SrcRoot into DestRoot.
func BuildFromCatalog(opts OrganizeOptions) (OrganizeStats, error) {
	rows, err := ReadCatalogTSV(opts.CatalogPath)
	if err != nil {
		return OrganizeStats{}, err
	}

	// Index master dates by group_id so EDITED/CROP variants without dates inherit their master's date.
	masterByGroup := make(map[string]CatalogRow)
	for _, r := range rows {
		if r.Role == catalog.RoleMaster || r.Role == catalog.RoleUnique {
			masterByGroup[r.GroupID] = r
		}
	}

	var stats OrganizeStats
	var outRows []CatalogRow
	claimed := make(map[string]string) // destRel -> sha256

	for _, r := range rows {
		switch r.Role {
		case catalog.RoleMaster, catalog.RoleUnique:
			// keep
		case catalog.RoleEdited, catalog.RoleCrop:
			if !opts.IncludeEdits {
				stats.SkippedDupes++
				continue
			}
		default: // DUPE
			stats.SkippedDupes++
			continue
		}

		var masterPtr *CatalogRow
		if m, ok := masterByGroup[r.GroupID]; ok && r.Role != catalog.RoleMaster && r.Role != catalog.RoleUnique {
			masterPtr = &m
		}

		destRel := computeTargetRelPath(r, masterPtr)
		destRel, collision, alreadySame := resolveCollision(opts.DestRoot, destRel, r.SHA256, claimed)
		if alreadySame {
			stats.SkippedKnown++
			continue
		}
		if collision {
			stats.Collisions++
		}
		claimed[destRel] = r.SHA256

		srcPath := filepath.Join(opts.SrcRoot, filepath.FromSlash(r.RelPath))
		dstPath := filepath.Join(opts.DestRoot, filepath.FromSlash(destRel))

		if !opts.DryRun {
			if err := copyFileWithDirs(srcPath, dstPath); err != nil {
				stats.Errors++
				fmt.Fprintf(os.Stderr, "error copying %s -> %s: %v\n", srcPath, dstPath, err)
				continue
			}
			if r.HasXMP {
				if err := copyFileWithDirs(srcPath+".xmp", dstPath+".xmp"); err == nil {
					stats.CopiedXMPs++
				}
			}
			if t, ok := trustedExifTime(r); ok {
				if err := os.Chtimes(dstPath, t, t); err == nil {
					stats.MtimesSet++
				}
			}
		}

		if r.Role == catalog.RoleEdited || r.Role == catalog.RoleCrop {
			stats.CopiedEdits++
		} else {
			stats.CopiedMasters++
		}
		stats.TotalBytes += r.SizeBytes

		updated := r
		updated.RelPath = destRel
		if updated.Reasons == "" {
			updated.Reasons = "src=" + r.RelPath
		} else {
			updated.Reasons = updated.Reasons + ",src=" + r.RelPath
		}
		outRows = append(outRows, updated)
	}

	if !opts.DryRun {
		destCatalog := filepath.Join(opts.DestRoot, "catalog.tsv")
		if err := WriteCatalogRowsTSV(destCatalog, outRows, false); err != nil {
			return stats, err
		}
	}

	return stats, nil
}

// AddOptions configures incremental import from a new drive into an existing organized library.
type AddOptions struct {
	SrcRoot       string
	DestRoot      string
	DryRun        bool
	IncludeVideos bool
	IncludeEdits  bool
	Workers       int
}

// AddFromSource scans SrcRoot and copies only new files not already present in DestRoot/catalog.tsv.
func AddFromSource(opts AddOptions) (OrganizeStats, error) {
	destCatalog := filepath.Join(opts.DestRoot, "catalog.tsv")
	existing, err := ReadCatalogTSV(destCatalog)
	if err != nil && !os.IsNotExist(err) {
		return OrganizeStats{}, err
	}

	knownSHA := make(map[string]bool, len(existing))
	knownPathBySHA := make(map[string]string, len(existing))
	var knownDHashes []uint64
	for _, r := range existing {
		if r.SHA256 != "" {
			knownSHA[r.SHA256] = true
			if _, ok := knownPathBySHA[r.SHA256]; !ok {
				knownPathBySHA[r.SHA256] = r.RelPath
			}
		}
		if r.DHash != "" {
			if v, err := strconv.ParseUint(r.DHash, 16, 64); err == nil {
				knownDHashes = append(knownDHashes, v)
			}
		}
	}

	_, groups, _, err := catalog.Run(catalog.Options{
		Root:          opts.SrcRoot,
		IncludeVideos: opts.IncludeVideos,
		Workers:       opts.Workers,
		ProgressFn: func(done, total int) {
			fmt.Printf("\r  scanned %d / %d files...", done, total)
		},
	})
	fmt.Println()
	if err != nil {
		return OrganizeStats{}, err
	}

	var stats OrganizeStats
	var newRows []CatalogRow
	claimed := make(map[string]string)

	mergeTakeoutXMP := func(dstMediaPath string, tm takeout.Meta) {
		xm := takeoutToXMP(tm)
		if xm.IsEmpty() {
			return
		}
		if opts.DryRun {
			stats.MergedXMPs++
			return
		}
		changed, err := xmp.MergeFile(dstMediaPath+".xmp", xm)
		if err != nil {
			stats.Errors++
			fmt.Fprintf(os.Stderr, "error merging xmp %s.xmp: %v\n", dstMediaPath, err)
			return
		}
		if changed {
			stats.MergedXMPs++
		}
	}

	for _, g := range groups {
		var masterRow *CatalogRow
		for _, e := range g.Entries {
			it := e.Item
			if knownSHA[it.SHA256] {
				stats.SkippedKnown++
				if it.HasTakeout {
					if rel, ok := knownPathBySHA[it.SHA256]; ok {
						mergeTakeoutXMP(filepath.Join(opts.DestRoot, filepath.FromSlash(rel)), it.Takeout)
					}
				}
				continue
			}
			switch e.Role {
			case catalog.RoleMaster, catalog.RoleUnique:
			case catalog.RoleEdited, catalog.RoleCrop:
				if !opts.IncludeEdits {
					stats.SkippedDupes++
					continue
				}
			default:
				stats.SkippedDupes++
				continue
			}

			r := itemToRow(g.ID, e)
			// Check if perceptual match to an already-organized photo -> place in edits/
			if r.Role == catalog.RoleMaster || r.Role == catalog.RoleUnique {
				if it.FP.Valid && matchesAnyDHash(it.FP.DHash, knownDHashes, 4) {
					r.Role = catalog.RoleEdited
					r.MatchType = "perceptual_existing"
				}
			}

			destRel := computeTargetRelPath(r, masterRow)
			destRel, collision, alreadySame := resolveCollision(opts.DestRoot, destRel, r.SHA256, claimed)
			if alreadySame {
				stats.SkippedKnown++
				continue
			}
			if collision {
				stats.Collisions++
			}
			claimed[destRel] = r.SHA256
			knownSHA[r.SHA256] = true
			knownPathBySHA[r.SHA256] = destRel

			srcPath := it.Path
			dstPath := filepath.Join(opts.DestRoot, filepath.FromSlash(destRel))

			if !opts.DryRun {
				if err := copyFileWithDirs(srcPath, dstPath); err != nil {
					stats.Errors++
					fmt.Fprintf(os.Stderr, "error copying %s -> %s: %v\n", srcPath, dstPath, err)
					continue
				}
				if r.HasXMP {
					if err := copyFileWithDirs(srcPath+".xmp", dstPath+".xmp"); err == nil {
						stats.CopiedXMPs++
					}
				}
				if t, ok := trustedExifTime(r); ok {
					if err := os.Chtimes(dstPath, t, t); err == nil {
						stats.MtimesSet++
					}
				}
			}
			if it.HasTakeout {
				mergeTakeoutXMP(dstPath, it.Takeout)
			}

			if r.Role == catalog.RoleEdited || r.Role == catalog.RoleCrop {
				stats.CopiedEdits++
			} else {
				stats.CopiedMasters++
				tmp := r
				masterRow = &tmp
			}
			stats.TotalBytes += r.SizeBytes

			updated := r
			updated.RelPath = destRel
			updated.GroupID = "ADD_" + g.ID
			newRows = append(newRows, updated)
		}
	}

	if !opts.DryRun && len(newRows) > 0 {
		appendMode := len(existing) > 0
		if err := WriteCatalogRowsTSV(destCatalog, newRows, appendMode); err != nil {
			return stats, err
		}
	}

	return stats, nil
}

func matchesAnyDHash(h uint64, list []uint64, maxDist int) bool {
	for _, other := range list {
		if imghash.HammingDistance(h, other) <= maxDist {
			return true
		}
	}
	return false
}

func itemToRow(groupID string, e catalog.GroupEntry) CatalogRow {
	it := e.Item
	dateStr := ""
	if !it.Date.BestDate.IsZero() {
		dateStr = it.Date.BestDate.Format("2006-01-02 15:04:05")
	}
	dhashStr := ""
	if it.FP.Valid {
		dhashStr = fmt.Sprintf("%016x", it.FP.DHash)
	}
	cam := strings.TrimSpace(it.Exif.Make + " " + it.Exif.Model)
	return CatalogRow{
		GroupID:      groupID,
		Role:         e.Role,
		MatchType:    e.MatchType,
		Confidence:   e.Confidence,
		RelPath:      it.RelPath,
		SizeBytes:    it.Size,
		Width:        it.Width,
		Height:       it.Height,
		SHA256:       it.SHA256,
		DHash:        dhashStr,
		BestDate:     dateStr,
		DateSource:   it.Date.DateSource,
		DateStatus:   it.Date.Status,
		Camera:       cam,
		FilenameDate: it.Date.FilenameDate,
		PathDate:     it.Date.PathDate,
		HasXMP:       it.HasXMP,
		Reasons:      e.Reasons,
	}
}

func computeTargetRelPath(r CatalogRow, master *CatalogRow) string {
	base := filepath.Base(r.RelPath)
	ext := strings.ToLower(filepath.Ext(base))
	isVideo := videoExts[ext]

	folder := folderForRow(r)
	if folder == "" && master != nil {
		folder = folderForRow(*master)
	}
	if folder == "" {
		folder = "undated/" + folderHint(r.RelPath)
	}

	if isVideo {
		folder = "videos/" + folder
	} else if r.Role == catalog.RoleEdited || r.Role == catalog.RoleCrop {
		folder = folder + "/edits"
	}

	return filepath.ToSlash(filepath.Join(folder, base))
}

func folderForRow(r CatalogRow) string {
	switch r.DateStatus {
	case "gopro_possible_reset":
		return "undated/gopro-resets"
	case "epoch_reset", "path_epoch_reset", "future_date":
		return "undated/epoch-resets"
	case "missing", "":
		return ""
	}

	// Trusted date (status == "ok" or "exif_path_mismatch" where EXIF is valid).
	if len(r.BestDate) >= 7 {
		year := r.BestDate[0:4]
		month := r.BestDate[5:7]
		if y, err := strconv.Atoi(year); err == nil && y >= 1995 {
			return year + "/" + month
		}
	}
	return ""
}

func folderHint(relPath string) string {
	slash := filepath.ToSlash(relPath)
	parts := strings.Split(slash, "/")
	for _, p := range parts[:len(parts)-1] {
		low := strings.ToLower(p)
		if low == "" || low == "pictures" || low == "photos" || low == "1969" || low == "12" || low == "31" {
			continue
		}
		// Return first meaningful folder name.
		clean := strings.Map(func(c rune) rune {
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
				return c
			}
			return '-'
		}, p)
		clean = strings.Trim(clean, "-")
		if clean != "" {
			return clean
		}
	}
	return "unsorted"
}

func takeoutToXMP(tm takeout.Meta) xmp.Metadata {
	xm := xmp.Metadata{
		Tags:        tm.Tags(),
		Description: tm.Description,
		HasGPS:      tm.HasGPS,
		Lat:         tm.Lat,
		Lon:         tm.Lon,
	}
	if tm.Favorited {
		xm.Rating = 5
	}
	return xm
}

func trustedExifTime(r CatalogRow) (time.Time, bool) {
	if r.DateSource != "exif_original" && r.DateSource != "exif_digitized" && r.DateSource != "takeout_json" {
		return time.Time{}, false
	}
	if r.DateStatus != "ok" && r.DateStatus != "exif_path_mismatch" {
		return time.Time{}, false
	}
	t, err := time.Parse("2006-01-02 15:04:05", r.BestDate)
	if err != nil || t.Year() < 1995 {
		return time.Time{}, false
	}
	return t, true
}

func resolveCollision(destRoot, destRel, sha string, claimed map[string]string) (string, bool, bool) {
	if existingSHA, ok := claimed[destRel]; ok {
		if existingSHA == sha {
			return destRel, false, true
		}
		return withHashSuffix(destRel, sha), true, false
	}
	full := filepath.Join(destRoot, filepath.FromSlash(destRel))
	if _, err := os.Stat(full); err == nil {
		return withHashSuffix(destRel, sha), true, false
	}
	return destRel, false, false
}

func withHashSuffix(rel, sha string) string {
	ext := filepath.Ext(rel)
	stem := strings.TrimSuffix(rel, ext)
	short := sha
	if len(short) > 8 {
		short = short[:8]
	}
	return stem + "_" + short + ext
}

func copyFileWithDirs(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// WriteCatalogRowsTSV writes or appends CatalogRow entries to a TSV file.
func WriteCatalogRowsTSV(path string, rows []CatalogRow, appendMode bool) error {
	flags := os.O_CREATE | os.O_WRONLY
	if appendMode {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(path, flags, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	w := bufio.NewWriterSize(f, 64*1024)
	if !appendMode {
		fmt.Fprintln(w, "group_id\trole\tmatch_type\tconfidence\trel_path\tsize_bytes\twidth\theight\tsha256\tdhash\tbest_date\tdate_source\tdate_status\tcamera\tfilename_date\tpath_date\thas_xmp\treasons")
	}
	for _, r := range rows {
		fmt.Fprintf(w, "%s\t%s\t%s\t%.3f\t%s\t%d\t%d\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%t\t%s\n",
			r.GroupID, r.Role, r.MatchType, r.Confidence, r.RelPath, r.SizeBytes,
			r.Width, r.Height, r.SHA256, r.DHash, r.BestDate, r.DateSource, r.DateStatus,
			r.Camera, r.FilenameDate, r.PathDate, r.HasXMP, r.Reasons)
	}
	return w.Flush()
}
