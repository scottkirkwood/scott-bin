package catalog

import (
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"photos/internal/dates"
	"photos/internal/exif"
	"photos/internal/imghash"
	"photos/internal/takeout"
)

// Item represents one scanned media file and its extracted metadata.
type Item struct {
	ID          int
	Path        string // absolute path
	RelPath     string // relative to root
	Ext         string // lowercase extension with dot
	Kind        string // "photo" or "video"
	Size        int64
	ModTime     time.Time
	SHA256      string
	Exif        exif.Metadata
	Date        dates.Analysis
	FP          imghash.Fingerprint
	HasXMP      bool
	HasTakeout  bool
	Takeout     takeout.Meta
	Width       int
	Height      int
	Orientation int
	Err         string
}

// Role in a duplicate/variant group.
const (
	RoleMaster = "MASTER"
	RoleDupe   = "DUPE"
	RoleEdited = "EDITED"
	RoleCrop   = "CROP"
	RoleUnique = "UNIQUE"
)

// GroupEntry is an Item with its assigned role and match info within a Group.
type GroupEntry struct {
	Item       *Item
	Role       string
	MatchType  string  // "master", "exact_sha256", "perceptual_edit", "crop", "unique"
	Confidence float64 // 0..1
	Reasons    string
}

// Group represents a set of related files (or a single unique file).
type Group struct {
	ID               string
	MatchSummary     string // "exact_sha256", "perceptual_edit", "crop", "mixed", "unique"
	Master           *Item
	Entries          []GroupEntry
	ReclaimableBytes int64
}

// Stats summarizes a scan and grouping run.
type Stats struct {
	TotalFiles         int
	PhotoFiles         int
	VideoFiles         int
	SkippedFiles       int
	ErrorFiles         int
	UniqueGroups       int
	DuplicateGroups    int
	ExactDupeFiles     int
	PerceptualEditFile int
	CropFiles          int
	SuspiciousDates    int
	GoProResetDates    int
	ReclaimableBytes   int64
	Duration           time.Duration
}

// Options configures scanning and matching.
type Options struct {
	Root          string
	IncludeVideos bool
	IncludeThumbs bool
	Workers       int
	ProgressFn    func(done, total int)
}

var photoExts = map[string]bool{
	".jpg":  true,
	".jpeg": true,
	".png":  true,
	".gif":  true,
	".cr2":  true,
	".tif":  true,
	".tiff": true,
}

var videoExts = map[string]bool{
	".avi": true,
	".mov": true,
	".mpg": true,
	".mp4": true,
	".vob": true,
	".dv":  true,
}

// Run scans opts.Root, extracts metadata/hashes, and groups duplicates/edits/crops.
func Run(opts Options) ([]*Item, []Group, Stats, error) {
	start := time.Now()
	if opts.Workers <= 0 {
		opts.Workers = runtime.NumCPU()
	}

	var paths []string
	var skipped int
	err := filepath.WalkDir(opts.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if !opts.IncludeThumbs {
				slash := strings.ToLower(filepath.ToSlash(p))
				if strings.Contains(slash, "/bibble catalog") && strings.HasSuffix(slash, "/thumbs") {
					return filepath.SkipDir
				}
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if photoExts[ext] || (opts.IncludeVideos && videoExts[ext]) {
			paths = append(paths, p)
		} else {
			skipped++
		}
		return nil
	})
	if err != nil {
		return nil, nil, Stats{}, err
	}

	sort.Strings(paths)
	items := make([]*Item, len(paths))
	now := time.Now()

	var doneCount atomic.Int64
	total := len(paths)
	jobs := make(chan int, 256)
	var wg sync.WaitGroup

	for w := 0; w < opts.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				items[idx] = processFile(idx, opts.Root, paths[idx], now)
				c := int(doneCount.Add(1))
				if opts.ProgressFn != nil && (c%250 == 0 || c == total) {
					opts.ProgressFn(c, total)
				}
			}
		}()
	}
	for i := range paths {
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	groups, stats := buildGroups(items, skipped, time.Since(start))
	return items, groups, stats, nil
}

func processFile(id int, root, absPath string, now time.Time) *Item {
	rel, err := filepath.Rel(root, absPath)
	if err != nil {
		rel = absPath
	}
	ext := strings.ToLower(filepath.Ext(absPath))
	kind := "photo"
	if videoExts[ext] {
		kind = "video"
	}

	it := &Item{
		ID:      id,
		Path:    absPath,
		RelPath: filepath.ToSlash(rel),
		Ext:     ext,
		Kind:    kind,
	}

	info, err := os.Stat(absPath)
	if err != nil {
		it.Err = err.Error()
		return it
	}
	it.Size = info.Size()
	it.ModTime = info.ModTime()

	if _, err := os.Stat(absPath + ".xmp"); err == nil {
		it.HasXMP = true
	}

	// Compute SHA-256.
	sum, err := hashFileSHA256(absPath)
	if err != nil {
		it.Err = err.Error()
		return it
	}
	it.SHA256 = sum

	if tm, ok := takeout.FindSidecar(absPath); ok {
		it.HasTakeout = true
		it.Takeout = tm
	}

	if kind == "video" {
		it.Date = dates.Analyze(it.RelPath, time.Time{}, "", "", "", now)
		if it.HasTakeout && !it.Takeout.TakenTime.IsZero() && (it.Date.DateSource == "none" || it.Date.DateSource == "path") {
			it.Date.BestDate = it.Takeout.TakenTime
			it.Date.DateSource = "takeout_json"
			it.Date.Status = "ok"
		}
		return it
	}

	// Parse EXIF (JPEG, TIFF, CR2).
	meta, _ := exif.ParseFile(absPath)
	it.Exif = meta
	it.Width = meta.Width
	it.Height = meta.Height
	it.Orientation = meta.Orientation

	exifDate, exifSrc := meta.BestDate()
	it.Date = dates.Analyze(it.RelPath, exifDate, exifSrc, meta.Make, meta.Model, now)
	if it.HasTakeout && !it.Takeout.TakenTime.IsZero() && (it.Date.DateSource == "none" || it.Date.DateSource == "path") {
		it.Date.BestDate = it.Takeout.TakenTime
		it.Date.DateSource = "takeout_json"
		it.Date.Status = "ok"
	}

	// Decode image for perceptual fingerprint.
	img, err := decodeForFingerprint(absPath, ext, meta)
	if err == nil && img != nil {
		it.FP = imghash.Compute(img, meta.Orientation)
		if it.Width == 0 || it.Height == 0 {
			b := img.Bounds()
			it.Width = b.Dx()
			it.Height = b.Dy()
		}
	}

	return it
}

func hashFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func decodeForFingerprint(path, ext string, meta exif.Metadata) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	if ext == ".cr2" && meta.PreviewOffset > 0 && meta.PreviewLength > 0 {
		sr := io.NewSectionReader(f, meta.PreviewOffset, meta.PreviewLength)
		img, _, err := image.Decode(sr)
		if err == nil {
			return img, nil
		}
	}

	img, _, err := image.Decode(f)
	return img, err
}

// unionFind tracks connected components and edge reasons.
type unionFind struct {
	parent []int
	rank   []int
}

func newUnionFind(n int) *unionFind {
	p := make([]int, n)
	for i := range p {
		p[i] = i
	}
	return &unionFind{parent: p, rank: make([]int, n)}
}

func (uf *unionFind) find(x int) int {
	for uf.parent[x] != x {
		uf.parent[x] = uf.parent[uf.parent[x]]
		x = uf.parent[x]
	}
	return x
}

func (uf *unionFind) union(a, b int) bool {
	ra, rb := uf.find(a), uf.find(b)
	if ra == rb {
		return false
	}
	if uf.rank[ra] < uf.rank[rb] {
		ra, rb = rb, ra
	}
	uf.parent[rb] = ra
	if uf.rank[ra] == uf.rank[rb] {
		uf.rank[ra]++
	}
	return true
}

type edgeInfo struct {
	matchType  string
	confidence float64
}

// SaveCache writes scanned items to a gob cache file.
func SaveCache(path string, items []*Item) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return gob.NewEncoder(f).Encode(items)
}

// LoadCache reads scanned items from a gob cache file.
func LoadCache(path string) ([]*Item, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var items []*Item
	if err := gob.NewDecoder(f).Decode(&items); err != nil {
		return nil, err
	}
	return items, nil
}

// Regroup re-runs grouping and master selection on previously scanned items.
func Regroup(items []*Item) ([]Group, Stats) {
	start := time.Now()
	return buildGroups(items, 0, time.Since(start))
}

func sameShutterEvent(a, b *Item) bool {
	if a.Date.DateSource != "exif_original" || b.Date.DateSource != "exif_original" {
		return true
	}
	if a.Date.Status != "ok" || b.Date.Status != "ok" {
		return true
	}
	diff := a.Date.BestDate.Sub(b.Date.BestDate)
	if diff < 0 {
		diff = -diff
	}
	if diff <= 2*time.Second {
		return true
	}
	// Allow exact-hour timezone shifts (up to 14 hours).
	if diff <= 14*time.Hour && diff%time.Hour == 0 {
		return true
	}
	return false
}

func buildGroups(items []*Item, skipped int, dur time.Duration) ([]Group, Stats) {
	n := len(items)
	uf := newUnionFind(n)
	stats := Stats{
		TotalFiles:   n,
		SkippedFiles: skipped,
		Duration:     dur,
	}

	// Track best match edge per item relative to its group.
	itemMatch := make([]edgeInfo, n)

	for _, it := range items {
		if it.Kind == "photo" {
			stats.PhotoFiles++
		} else {
			stats.VideoFiles++
		}
		if it.Err != "" {
			stats.ErrorFiles++
		}
		switch it.Date.Status {
		case "gopro_possible_reset":
			stats.GoProResetDates++
			stats.SuspiciousDates++
		case "epoch_reset", "future_date", "path_epoch_reset", "exif_path_mismatch":
			stats.SuspiciousDates++
		}
	}

	// Stage 1: Exact SHA-256 grouping.
	bySHA := make(map[string][]int, n)
	for i, it := range items {
		if it.SHA256 == "" {
			continue
		}
		bySHA[it.SHA256] = append(bySHA[it.SHA256], i)
	}

	var reps []int // one representative per unique SHA256
	for _, ids := range bySHA {
		rep := ids[0]
		reps = append(reps, rep)
		for _, id := range ids[1:] {
			uf.union(rep, id)
			itemMatch[id] = edgeInfo{matchType: "exact_sha256", confidence: 1.0}
		}
	}
	sort.Ints(reps)

	// Stage 2: Perceptual near-duplicate / cleanup matching using 4x16-bit LSH bands on DHash and AHash.
	dhashBands := make(map[uint32][]int, len(reps)*4)
	ahashBands := make(map[uint32][]int, len(reps)*4)
	for _, id := range reps {
		fp := items[id].FP
		if !fp.Valid {
			continue
		}
		for b := 0; b < 4; b++ {
			dk := uint32(b)<<16 | uint32((fp.DHash>>(b*16))&0xFFFF)
			dhashBands[dk] = append(dhashBands[dk], id)
			ak := uint32(b)<<16 | uint32((fp.AHash>>(b*16))&0xFFFF)
			ahashBands[ak] = append(ahashBands[ak], id)
		}
	}

	checkedPairs := make(map[uint64]bool, len(reps)*2)
	pairKey := func(a, b int) uint64 {
		if a > b {
			a, b = b, a
		}
		return uint64(a)<<32 | uint64(b)
	}

	tryPerceptual := func(a, b int) {
		ra, rb := uf.find(a), uf.find(b)
		if ra == rb {
			return
		}
		pk := pairKey(a, b)
		if checkedPairs[pk] {
			return
		}
		checkedPairs[pk] = true

		ia, ib := items[a], items[b]
		if !ia.FP.Valid || !ib.FP.Valid {
			return
		}
		if !sameShutterEvent(ia, ib) || !sameShutterEvent(items[ra], items[rb]) {
			return
		}
		dDist := imghash.HammingDistance(ia.FP.DHash, ib.FP.DHash)
		aDist := imghash.HammingDistance(ia.FP.AHash, ib.FP.AHash)
		if dDist > 8 && aDist > 8 {
			return
		}
		if !aspectClose(ia.FP.Width, ia.FP.Height, ib.FP.Width, ib.FP.Height, 1.12) {
			return
		}
		ncc := imghash.ThumbNCC(ia.FP, ib.FP)
		if ncc >= 0.88 {
			uf.union(a, b)
			if itemMatch[b].matchType == "" {
				itemMatch[b] = edgeInfo{matchType: "perceptual_edit", confidence: ncc}
			}
			if itemMatch[a].matchType == "" {
				itemMatch[a] = edgeInfo{matchType: "perceptual_edit", confidence: ncc}
			}
		}
	}

	for _, bucket := range dhashBands {
		if len(bucket) < 2 || len(bucket) > 200 {
			continue
		}
		for i := 0; i < len(bucket); i++ {
			for j := i + 1; j < len(bucket); j++ {
				tryPerceptual(bucket[i], bucket[j])
			}
		}
	}
	for _, bucket := range ahashBands {
		if len(bucket) < 2 || len(bucket) > 200 {
			continue
		}
		for i := 0; i < len(bucket); i++ {
			for j := i + 1; j < len(bucket); j++ {
				tryPerceptual(bucket[i], bucket[j])
			}
		}
	}

	// Stage 3: Crop detection among remaining distinct perceptual groups.
	// Candidate sources: same EXIF DateTimeOriginal, same normalized stem, or CenterDHash band match.
	byExifSec := make(map[int64][]int)
	byStem := make(map[string][]int)
	centerBands := make(map[uint32][]int)

	for _, id := range reps {
		it := items[id]
		if !it.FP.Valid {
			continue
		}
		if it.Date.DateSource == "exif_original" && it.Date.Status == "ok" {
			sec := it.Date.BestDate.Unix()
			byExifSec[sec] = append(byExifSec[sec], id)
		}
		if len(it.Date.NormalizedStem) >= 4 {
			byStem[it.Date.NormalizedStem] = append(byStem[it.Date.NormalizedStem], id)
		}
		for b := 0; b < 4; b++ {
			ck := uint32(b)<<16 | uint32((it.FP.CenterDHash>>(b*16))&0xFFFF)
			centerBands[ck] = append(centerBands[ck], id)
			// Also cross-index DHash against CenterDHash bands to catch center crops!
			dk := uint32(b)<<16 | uint32((it.FP.DHash>>(b*16))&0xFFFF)
			centerBands[dk] = append(centerBands[dk], id)
		}
	}

	tryCrop := func(a, b int) {
		ra, rb := uf.find(a), uf.find(b)
		if ra == rb {
			return
		}
		pk := pairKey(a, b)
		if checkedPairs[pk] {
			return
		}
		checkedPairs[pk] = true

		ia, ib := items[a], items[b]
		if !ia.FP.Valid || !ib.FP.Valid {
			return
		}
		if !sameShutterEvent(ia, ib) || !sameShutterEvent(items[ra], items[rb]) {
			return
		}
		large, small := ia, ib
		smallID := b
		if int64(ib.FP.Width)*int64(ib.FP.Height) > int64(ia.FP.Width)*int64(ia.FP.Height) {
			large, small = ib, ia
			smallID = a
		}
		if small.FP.Width < 64 || small.FP.Height < 64 {
			return
		}
		if ok, ncc := imghash.DetectCrop(large.FP, small.FP); ok {
			uf.union(a, b)
			// If dimensions & aspect are essentially identical (e.g. RAW+JPG pair), treat as perceptual_edit.
			if small.FP.Width == large.FP.Width && small.FP.Height == large.FP.Height {
				if itemMatch[smallID].matchType == "" {
					itemMatch[smallID] = edgeInfo{matchType: "perceptual_edit", confidence: ncc}
				}
			} else if itemMatch[smallID].matchType == "" {
				itemMatch[smallID] = edgeInfo{matchType: "crop", confidence: ncc}
			}
		}
	}

	for _, bucket := range byExifSec {
		if len(bucket) < 2 || len(bucket) > 50 {
			continue
		}
		for i := 0; i < len(bucket); i++ {
			for j := i + 1; j < len(bucket); j++ {
				tryCrop(bucket[i], bucket[j])
			}
		}
	}
	for _, bucket := range byStem {
		if len(bucket) < 2 || len(bucket) > 50 {
			continue
		}
		for i := 0; i < len(bucket); i++ {
			for j := i + 1; j < len(bucket); j++ {
				tryCrop(bucket[i], bucket[j])
			}
		}
	}
	for _, bucket := range centerBands {
		if len(bucket) < 2 || len(bucket) > 80 {
			continue
		}
		for i := 0; i < len(bucket); i++ {
			for j := i + 1; j < len(bucket); j++ {
				tryCrop(bucket[i], bucket[j])
			}
		}
	}

	// Collect connected components.
	compMap := make(map[int][]*Item)
	for i, it := range items {
		root := uf.find(i)
		compMap[root] = append(compMap[root], it)
	}

	var groups []Group
	for _, members := range compMap {
		if len(members) == 1 {
			it := members[0]
			groups = append(groups, Group{
				MatchSummary: "unique",
				Master:       it,
				Entries: []GroupEntry{{
					Item:       it,
					Role:       RoleUnique,
					MatchType:  "unique",
					Confidence: 1.0,
				}},
			})
			stats.UniqueGroups++
			continue
		}

		// Pick Master.
		bestIdx := 0
		bestScore, bestReasons := scoreMaster(members[0])
		for i := 1; i < len(members); i++ {
			sc, rs := scoreMaster(members[i])
			if sc > bestScore || (sc == bestScore && members[i].RelPath < members[bestIdx].RelPath) {
				bestScore = sc
				bestReasons = rs
				bestIdx = i
			}
		}
		master := members[bestIdx]

		var entries []GroupEntry
		var reclaim int64
		hasExact, hasEdit, hasCrop := false, false, false

		for i, m := range members {
			if i == bestIdx {
				entries = append(entries, GroupEntry{
					Item:       m,
					Role:       RoleMaster,
					MatchType:  "master",
					Confidence: 1.0,
					Reasons:    bestReasons,
				})
				continue
			}

			reclaim += m.Size
			role := RoleDupe
			mt := itemMatch[m.ID].matchType
			conf := itemMatch[m.ID].confidence

			switch {
			case m.SHA256 == master.SHA256:
				mt = "exact_sha256"
				conf = 1.0
				role = RoleDupe
				hasExact = true
			case mt == "crop" || (isSignificantlySmaller(m, master) && !aspectClose(m.Width, m.Height, master.Width, master.Height, 1.08)):
				if mt == "" {
					mt = "crop"
				}
				role = RoleCrop
				hasCrop = true
			default:
				if mt == "" {
					mt = "perceptual_edit"
				}
				if conf == 0 && m.FP.Valid && master.FP.Valid {
					conf = imghash.ThumbNCC(master.FP, m.FP)
				}
				if m.Width == master.Width && m.Height == master.Height && m.Ext == master.Ext {
					role = RoleDupe
				} else {
					role = RoleEdited
				}
				hasEdit = true
			}

			switch role {
			case RoleDupe:
				stats.ExactDupeFiles++
			case RoleEdited:
				stats.PerceptualEditFile++
			case RoleCrop:
				stats.CropFiles++
			}

			entries = append(entries, GroupEntry{
				Item:       m,
				Role:       role,
				MatchType:  mt,
				Confidence: conf,
			})
		}

		// Sort entries: MASTER first, then by role/path.
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].Role == RoleMaster {
				return true
			}
			if entries[j].Role == RoleMaster {
				return false
			}
			return entries[i].Item.RelPath < entries[j].Item.RelPath
		})

		summary := "mixed"
		switch {
		case hasExact && !hasEdit && !hasCrop:
			summary = "exact_sha256"
		case !hasExact && hasEdit && !hasCrop:
			summary = "perceptual_edit"
		case !hasExact && !hasEdit && hasCrop:
			summary = "crop"
		}

		stats.DuplicateGroups++
		stats.ReclaimableBytes += reclaim
		groups = append(groups, Group{
			MatchSummary:     summary,
			Master:           master,
			Entries:          entries,
			ReclaimableBytes: reclaim,
		})
	}

	// Sort groups: duplicate groups first (largest reclaimable bytes first), then unique.
	sort.Slice(groups, func(i, j int) bool {
		di := len(groups[i].Entries) > 1
		dj := len(groups[j].Entries) > 1
		if di != dj {
			return di
		}
		if di && groups[i].ReclaimableBytes != groups[j].ReclaimableBytes {
			return groups[i].ReclaimableBytes > groups[j].ReclaimableBytes
		}
		return groups[i].Master.RelPath < groups[j].Master.RelPath
	})

	dupNum := 1
	uniqNum := 1
	for i := range groups {
		if len(groups[i].Entries) > 1 {
			groups[i].ID = fmt.Sprintf("G%05d", dupNum)
			dupNum++
		} else {
			groups[i].ID = fmt.Sprintf("U%05d", uniqNum)
			uniqNum++
		}
	}

	return groups, stats
}

func aspectClose(w1, h1, w2, h2 int, tol float64) bool {
	if w1 <= 0 || h1 <= 0 || w2 <= 0 || h2 <= 0 {
		return false
	}
	a1 := float64(w1) / float64(h1)
	a2 := float64(w2) / float64(h2)
	r := a1 / a2
	if r < 1 {
		r = 1 / r
	}
	return r <= tol
}

func isSignificantlySmaller(a, b *Item) bool {
	pa := int64(a.Width) * int64(a.Height)
	pb := int64(b.Width) * int64(b.Height)
	return pa > 0 && pb > 0 && float64(pa) < float64(pb)*0.85
}

func scoreMaster(it *Item) (int64, string) {
	var score int64
	var reasons []string

	// 1. Format priority
	switch it.Ext {
	case ".cr2":
		score += 400_000_000
		reasons = append(reasons, "raw_cr2")
	case ".tif", ".tiff":
		score += 350_000_000
		reasons = append(reasons, "tiff")
	case ".jpg", ".jpeg":
		score += 300_000_000
	case ".png":
		score += 200_000_000
	default:
		score += 100_000_000
	}

	// 2. Resolution (pixels)
	pixels := int64(it.Width) * int64(it.Height)
	score += pixels * 10
	if pixels > 0 {
		reasons = append(reasons, fmt.Sprintf("%dx%d", it.Width, it.Height))
	}

	// 3. File size (bytes / 1024)
	score += it.Size / 1024

	// 4. EXIF date quality
	if it.Date.DateSource == "exif_original" && it.Date.Status == "ok" {
		score += 500_000
		reasons = append(reasons, "valid_exif")
	} else if it.Date.Status == "epoch_reset" || it.Date.Status == "path_epoch_reset" || it.Date.Status == "gopro_possible_reset" {
		score -= 300_000
	}

	// 5. Path quality
	lowerPath := strings.ToLower(it.RelPath)
	switch {
	case strings.Contains(lowerPath, "/1969/") || strings.HasPrefix(lowerPath, "pictures/1969/"):
		score -= 400_000
	case strings.Contains(lowerPath, "picasa exports") || strings.Contains(lowerPath, "downloaded albums") || strings.Contains(lowerPath, "/experiments/"):
		score -= 250_000
	case strings.HasPrefix(lowerPath, "pictures/20") || strings.HasPrefix(lowerPath, "photos/20"):
		score += 150_000
		reasons = append(reasons, "canonical_path")
	}

	if it.HasXMP {
		score += 50_000
		reasons = append(reasons, "has_xmp")
	}

	base := strings.ToLower(filepath.Base(it.RelPath))
	if strings.Contains(base, "_pregamma_") || strings.Contains(base, "copy of") || strings.Contains(base, " (1)") {
		score -= 200_000
	}

	return score, strings.Join(reasons, ",")
}
