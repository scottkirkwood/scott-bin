package ui

import (
	"bufio"
	"bytes"
	"encoding/gob"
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
	"time"

	"photos/internal/dates"
	"photos/internal/exif"
	"photos/internal/imgedit"
	"photos/internal/xmp"
)

// PhotoItem is the JSON record sent to the Web Components UI for each JPEG in the library.
type PhotoItem struct {
	RelPath     string   `json:"rel"`
	Date        string   `json:"date"`       // "YYYY-MM-DD HH:MM:SS" (or file mtime fallback)
	YearMonth   string   `json:"ym"`         // "YYYY-MM" or "undated"
	Timestamp   int64    `json:"ts"`         // Unix seconds for fast client sorting
	Width       int      `json:"w"`          // Display width (accounting for EXIF orientation)
	Height      int      `json:"h"`          // Display height (accounting for EXIF orientation)
	Orientation int      `json:"orient"`     // Current EXIF orientation (1..8)
	Camera      string   `json:"cam,omitempty"`
	Rating      int      `json:"rating"`     // -1..5
	Tags        []string `json:"tags,omitempty"`
	Description string   `json:"desc,omitempty"`
	MtimeNano   int64    `json:"v"`          // Cache-busting version token
	HasOriginal bool     `json:"hasOrig,omitempty"`
	OrigWidth   int      `json:"origW,omitempty"`
	OrigHeight  int      `json:"origH,omitempty"`
	OrigMtime   int64    `json:"origV,omitempty"`
	HasGPS      bool     `json:"hasGps,omitempty"`
	Lat         float64  `json:"lat,omitempty"`
	Lon         float64  `json:"lon,omitempty"`
	AISummary   string   `json:"aiDesc,omitempty"`
}

type cachedEntry struct {
	Item         PhotoItem
	FileSize     int64
	MtimeNano    int64
	XMPMtimeNano int64
	SchemaVer    int
}

const currentIndexSchemaVer = 3

type triageEntry struct {
	Tags   []string
	Reason string
}

// Library manages the in-memory photo index, persistent gob cache, and Originals/Trash vault.
type Library struct {
	Root          string
	OriginalsRoot string
	TrashRoot     string
	CacheDir      string
	Vault         imgedit.Vault

	mu        sync.RWMutex
	byRel     map[string]PhotoItem
	order     []string // sorted newest-first by default
	triageMap map[string]triageEntry
	loaded    bool
}

// NewLibrary creates a Library rooted at libraryRoot with originals in originalsRoot and trash in trashRoot.
func NewLibrary(libraryRoot, originalsRoot, trashRoot, cacheDir string) *Library {
	if trashRoot == "" && libraryRoot != "" {
		trashRoot = filepath.Join(filepath.Dir(libraryRoot), "trash")
	}
	return &Library{
		Root:          libraryRoot,
		OriginalsRoot: originalsRoot,
		TrashRoot:     trashRoot,
		CacheDir:      cacheDir,
		Vault: imgedit.Vault{
			LibraryRoot:   libraryRoot,
			OriginalsRoot: originalsRoot,
			TrashRoot:     trashRoot,
		},
		byRel: make(map[string]PhotoItem),
	}
}

type diskFileInfo struct {
	rel          string
	abs          string
	size         int64
	mtime        time.Time
	xmpMtimeNano int64
}

type origMeta struct {
	mtimeNano int64
	w, h      int
}

// Scan walks Root, reuses unchanged records from CacheDir/index_v1.gob, parses new/changed JPEGs & XMPs,
// and populates the in-memory index.
func (lib *Library) Scan() (int, time.Duration, error) {
	start := time.Now()

	st, err := os.Stat(lib.Root)
	if err != nil || !st.IsDir() {
		return 0, 0, fmt.Errorf("library root %s is not an accessible directory: %w", lib.Root, err)
	}

	origMap := lib.scanOriginals()
	triageMap := lib.loadTriageTSV()
	prevCache := lib.loadGobCache()

	// Walk library once, collecting JPEG files and XMP sidecar mtimes.
	xmpMtimes := make(map[string]int64, 4096)
	var rawFiles []diskFileInfo

	walkErr := filepath.WalkDir(lib.Root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if strings.HasPrefix(name, ".") || name == "videos" {
				if path != lib.Root {
					return filepath.SkipDir
				}
			}
			return nil
		}
		lower := strings.ToLower(name)
		if strings.HasSuffix(lower, ".xmp") {
			if info, iErr := d.Info(); iErr == nil {
				basePath := path[:len(path)-4] // strip .xmp
				xmpMtimes[basePath] = info.ModTime().UnixNano()
			}
			return nil
		}
		if !isJPEGName(lower) {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil {
			return nil
		}
		rel, rErr := filepath.Rel(lib.Root, path)
		if rErr != nil {
			return nil
		}
		rawFiles = append(rawFiles, diskFileInfo{
			rel:   filepath.ToSlash(rel),
			abs:   path,
			size:  info.Size(),
			mtime: info.ModTime(),
		})
		return nil
	})
	if walkErr != nil {
		return 0, 0, walkErr
	}

	for i := range rawFiles {
		rawFiles[i].xmpMtimeNano = xmpMtimes[rawFiles[i].abs]
	}

	results := make([]cachedEntry, len(rawFiles))
	var toParse []int
	for i, f := range rawFiles {
		prev, ok := prevCache[f.rel]
		needsUpgrade := ok && prev.SchemaVer < currentIndexSchemaVer
		if ok && !needsUpgrade &&
			prev.FileSize == f.size &&
			prev.MtimeNano == f.mtime.UnixNano() &&
			prev.XMPMtimeNano == f.xmpMtimeNano {
			prev.SchemaVer = currentIndexSchemaVer
			results[i] = prev
		} else {
			toParse = append(toParse, i)
		}
	}

	if len(toParse) > 0 {
		now := time.Now()
		workers := runtime.NumCPU()
		if workers > len(toParse) {
			workers = len(toParse)
		}
		if workers < 1 {
			workers = 1
		}
		ch := make(chan int, workers*2)
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range ch {
					f := rawFiles[idx]
					item := buildPhotoItem(f.rel, f.abs, f.mtime, now)
					results[idx] = cachedEntry{
						Item:         item,
						FileSize:     f.size,
						MtimeNano:    f.mtime.UnixNano(),
						XMPMtimeNano: f.xmpMtimeNano,
						SchemaVer:    currentIndexSchemaVer,
					}
				}
			}()
		}
		for _, idx := range toParse {
			ch <- idx
		}
		close(ch)
		wg.Wait()
	}

	newByRel := make(map[string]PhotoItem, len(results))
	newCache := make(map[string]cachedEntry, len(results))
	newOrder := make([]string, 0, len(results))

	for _, ce := range results {
		item := ce.Item
		if om, has := origMap[item.RelPath]; has {
			item.HasOriginal = true
			item.OrigMtime = om.mtimeNano
			item.OrigWidth = om.w
			item.OrigHeight = om.h
		} else {
			item.HasOriginal = false
			item.OrigMtime = 0
			item.OrigWidth = 0
			item.OrigHeight = 0
		}
		applyTriageOverlay(&item, triageMap)
		ce.Item = item
		newByRel[item.RelPath] = item
		newCache[item.RelPath] = ce
		newOrder = append(newOrder, item.RelPath)
	}

	sortRelPathsByTimeDesc(newOrder, newByRel)

	lib.mu.Lock()
	lib.byRel = newByRel
	lib.order = newOrder
	lib.triageMap = triageMap
	lib.loaded = true
	lib.mu.Unlock()

	if len(toParse) > 0 {
		_ = lib.saveGobCache(newCache)
	}
	return len(newOrder), time.Since(start), nil
}

func isJPEGName(lower string) bool {
	return (strings.HasSuffix(lower, ".jpg") || strings.HasSuffix(lower, ".jpeg")) &&
		!strings.Contains(lower, ".tmp")
}

func (lib *Library) scanOriginals() map[string]origMeta {
	out := make(map[string]origMeta)
	if lib.OriginalsRoot == "" {
		return out
	}
	st, err := os.Stat(lib.OriginalsRoot)
	if err != nil || !st.IsDir() {
		return out
	}
	_ = filepath.WalkDir(lib.OriginalsRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !isJPEGName(strings.ToLower(d.Name())) {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil {
			return nil
		}
		rel, rErr := filepath.Rel(lib.OriginalsRoot, path)
		if rErr != nil {
			return nil
		}
		w, h := orientedDimsFromFile(path)
		out[filepath.ToSlash(rel)] = origMeta{
			mtimeNano: info.ModTime().UnixNano(),
			w:         w,
			h:         h,
		}
		return nil
	})
	return out
}

func orientedDimsFromFile(absPath string) (int, int) {
	meta, err := parseHeaderFast(absPath)
	if err == nil && meta.Width > 0 && meta.Height > 0 {
		w, h := meta.Width, meta.Height
		if meta.Orientation >= 5 && meta.Orientation <= 8 {
			w, h = h, w
		}
		return w, h
	}
	return decodeFallbackDims(absPath)
}

func hasSuspiciousCachedYM(rel, cachedYM string) bool {
	// If rel starts with "YYYY/MM/", check whether cachedYM disagrees (e.g. darktable import date 2026-11).
	if len(rel) >= 7 && rel[4] == '/' {
		pathYM := rel[:4] + "-" + rel[5:7]
		if pathYM[0] >= '1' && pathYM[0] <= '2' && cachedYM != pathYM {
			return true
		}
	}
	return false
}

// parseHeaderFast reads the first 64KB in a single syscall before falling back to file ReaderAt,
// cutting syscalls per JPEG by ~10x on ZFS.
func parseHeaderFast(abs string) (exif.Metadata, error) {
	f, err := os.Open(abs)
	if err != nil {
		return exif.Metadata{}, err
	}
	defer f.Close()

	var buf [65536]byte
	n, rErr := io.ReadFull(f, buf[:])
	if n >= 4 && (rErr == nil || rErr == io.ErrUnexpectedEOF || rErr == io.EOF) {
		meta, pErr := exif.Parse(bytes.NewReader(buf[:n]))
		if pErr == nil && meta.Width > 0 && meta.Height > 0 {
			return meta, nil
		}
		// If SOF0 was past 64KB (e.g. large APP1/ICC profile), parse via file ReaderAt.
		if pErr == nil {
			return exif.Parse(f)
		}
		return exif.Metadata{}, pErr
	}
	return exif.Parse(f)
}

func decodeFallbackDims(abs string) (int, int) {
	f, err := os.Open(abs)
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}

func buildPhotoItem(rel, abs string, mtime, now time.Time) PhotoItem {
	meta, _ := parseHeaderFast(abs)
	xdoc, _ := xmp.ReadFile(abs + ".xmp")

	orient := meta.Orientation
	if orient < 1 || orient > 8 {
		if xdoc.Orientation >= 1 && xdoc.Orientation <= 8 {
			orient = xdoc.Orientation
		} else {
			orient = 1
		}
	}
	w, h := meta.Width, meta.Height
	if w == 0 || h == 0 {
		w, h = decodeFallbackDims(abs)
	} else if orient >= 5 && orient <= 8 {
		w, h = h, w
	}

	// Prefer genuine JPEG EXIF date -> filename date -> directory YYYY/MM path date.
	// Only fall back to xdoc.DateTimeOriginal when all three are missing, because darktable writes
	// file import mtime into exif:DateTimeOriginal when importing EXIF-less images (such as PNGs).
	exifDate, exifSource := meta.BestDate()
	da := dates.Analyze(rel, exifDate, exifSource, meta.Make, meta.Model, now)
	if da.BestDate.IsZero() && xdoc.DateTimeOriginal != "" {
		if t, ok := parseLooseDateTime(xdoc.DateTimeOriginal); ok {
			da.BestDate = t
			da.DateSource = "xmp_original"
		}
	}

	bestTime := da.BestDate
	if bestTime.IsZero() {
		bestTime = mtime
	}
	ym := "undated"
	if !da.BestDate.IsZero() {
		ym = da.BestDate.Format("2006-01")
	} else if da.PathDate != "" && len(da.PathDate) >= 7 {
		ym = da.PathDate[:7]
	}

	cam := collapseDuplicateCameraBrand(meta.Make, meta.Model)

	hasGPS := meta.HasGPS
	lat, lon := meta.GPSLat, meta.GPSLon
	if !hasGPS && xdoc.HasGPS {
		hasGPS = true
		lat = xdoc.Lat
		lon = xdoc.Lon
	}

	return PhotoItem{
		RelPath:     rel,
		Date:        bestTime.Format("2006-01-02 15:04:05"),
		YearMonth:   ym,
		Timestamp:   bestTime.Unix(),
		Width:       w,
		Height:      h,
		Orientation: orient,
		Camera:      cam,
		Rating:      xdoc.Rating,
		Tags:        xdoc.Tags,
		Description: xdoc.Description,
		MtimeNano:   mtime.UnixNano(),
		HasGPS:      hasGPS,
		Lat:         lat,
		Lon:         lon,
	}
}

func collapseDuplicateCameraBrand(makeStr, modelStr string) string {
	makeStr = strings.TrimSpace(makeStr)
	modelStr = strings.TrimSpace(modelStr)
	if makeStr == "" {
		return modelStr
	}
	if modelStr == "" {
		return makeStr
	}
	if strings.HasPrefix(strings.ToLower(modelStr), strings.ToLower(makeStr)) {
		return modelStr
	}
	return makeStr + " " + modelStr
}

func parseLooseDateTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if len(s) >= 19 {
		head := s[:19]
		parts := strings.SplitN(head, " ", 2)
		if len(parts) == 2 {
			norm := strings.ReplaceAll(parts[0], ":", "-") + " " + parts[1]
			if t, err := time.Parse("2006-01-02 15:04:05", norm); err == nil {
				return t, true
			}
		}
	}
	return time.Time{}, false
}

// RefreshOne re-reads a single photo's JPEG & XMP metadata and original vault state, updating the index.
func (lib *Library) RefreshOne(relPath string) (PhotoItem, error) {
	abs, err := lib.Vault.LibraryPath(relPath)
	if err != nil {
		return PhotoItem{}, err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return PhotoItem{}, err
	}
	relSlash := filepath.ToSlash(relPath)
	item := buildPhotoItem(relSlash, abs, st.ModTime(), time.Now())

	if origAbs, oErr := lib.Vault.OriginalPath(relSlash); oErr == nil {
		if ost, sErr := os.Stat(origAbs); sErr == nil && !ost.IsDir() {
			item.HasOriginal = true
			item.OrigMtime = ost.ModTime().UnixNano()
			item.OrigWidth, item.OrigHeight = orientedDimsFromFile(origAbs)
		}
	}

	lib.mu.Lock()
	applyTriageOverlay(&item, lib.triageMap)
	_, existed := lib.byRel[relSlash]
	lib.byRel[relSlash] = item
	if !existed {
		lib.order = append(lib.order, relSlash)
		sortRelPathsByTimeDesc(lib.order, lib.byRel)
	}
	lib.mu.Unlock()
	return item, nil
}

// RemoveMany removes trashed relative paths from the active in-memory index.
func (lib *Library) RemoveMany(relPaths []string) {
	rem := make(map[string]bool, len(relPaths))
	for _, r := range relPaths {
		rem[filepath.ToSlash(r)] = true
	}
	lib.mu.Lock()
	defer lib.mu.Unlock()
	for r := range rem {
		delete(lib.byRel, r)
	}
	filtered := lib.order[:0]
	for _, r := range lib.order {
		if !rem[r] {
			filtered = append(filtered, r)
		}
	}
	lib.order = filtered
}

// TrashCount returns the number of JPEG photos currently sitting in TrashRoot.
func (lib *Library) TrashCount() int {
	if lib.TrashRoot == "" {
		return 0
	}
	st, err := os.Stat(lib.TrashRoot)
	if err != nil || !st.IsDir() {
		return 0
	}
	count := 0
	_ = filepath.WalkDir(lib.TrashRoot, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && isJPEGName(strings.ToLower(d.Name())) {
			count++
		}
		return nil
	})
	return count
}

// ListTrash scans TrashRoot and returns PhotoItems for all currently trashed JPEGs (newest-first).
func (lib *Library) ListTrash() []PhotoItem {
	if lib.TrashRoot == "" {
		return nil
	}
	st, err := os.Stat(lib.TrashRoot)
	if err != nil || !st.IsDir() {
		return nil
	}
	now := time.Now()
	lib.mu.RLock()
	tMap := lib.triageMap
	lib.mu.RUnlock()

	var items []PhotoItem
	_ = filepath.WalkDir(lib.TrashRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !isJPEGName(strings.ToLower(d.Name())) {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil {
			return nil
		}
		rel, rErr := filepath.Rel(lib.TrashRoot, path)
		if rErr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		it := buildPhotoItem(relSlash, path, info.ModTime(), now)
		applyTriageOverlay(&it, tMap)
		items = append(items, it)
		return nil
	})
	sort.Slice(items, func(i, j int) bool {
		if items[i].Timestamp != items[j].Timestamp {
			return items[i].Timestamp > items[j].Timestamp
		}
		return items[i].RelPath < items[j].RelPath
	})
	return items
}

func (lib *Library) loadTriageTSV() map[string]triageEntry {
	out := make(map[string]triageEntry)
	p := filepath.Join(lib.Root, "triage.tsv")
	f, err := os.Open(p)
	if err != nil {
		return out
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "rel_path\t") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) < 8 {
			continue
		}
		rel := filepath.ToSlash(strings.TrimSpace(cols[0]))
		var tags []string
		for _, t := range strings.Split(cols[6], ",") {
			t = strings.TrimSpace(t)
			if t != "" {
				tags = append(tags, t)
			}
		}
		out[rel] = triageEntry{
			Tags:   tags,
			Reason: strings.TrimSpace(cols[7]),
		}
	}
	return out
}

func applyTriageOverlay(item *PhotoItem, triageMap map[string]triageEntry) {
	if len(triageMap) == 0 {
		return
	}
	te, ok := triageMap[item.RelPath]
	if !ok {
		return
	}
	if te.Reason != "" {
		item.AISummary = te.Reason
	}
	if len(te.Tags) > 0 {
		seen := make(map[string]bool, len(item.Tags))
		for _, existing := range item.Tags {
			seen[existing] = true
		}
		for _, t := range te.Tags {
			if !seen[t] {
				seen[t] = true
				item.Tags = append(item.Tags, t)
			}
		}
	}
}

// Get returns a single PhotoItem by relative path.
func (lib *Library) Get(relPath string) (PhotoItem, bool) {
	lib.mu.RLock()
	defer lib.mu.RUnlock()
	it, ok := lib.byRel[filepath.ToSlash(relPath)]
	return it, ok
}

// Snapshot returns all indexed photos in default newest-first order plus sorted unique tag counts.
func (lib *Library) Snapshot() ([]PhotoItem, map[string]int) {
	lib.mu.RLock()
	defer lib.mu.RUnlock()

	items := make([]PhotoItem, 0, len(lib.order))
	tagCounts := make(map[string]int)
	for _, rel := range lib.order {
		it := lib.byRel[rel]
		items = append(items, it)
		for _, t := range it.Tags {
			tagCounts[t]++
		}
	}
	return items, tagCounts
}

func sortRelPathsByTimeDesc(order []string, byRel map[string]PhotoItem) {
	sort.Slice(order, func(i, j int) bool {
		a := byRel[order[i]]
		b := byRel[order[j]]
		if a.Timestamp != b.Timestamp {
			return a.Timestamp > b.Timestamp
		}
		return a.RelPath < b.RelPath
	})
}

func (lib *Library) gobCachePath() string {
	if lib.CacheDir == "" {
		return ""
	}
	return filepath.Join(lib.CacheDir, "index_v1.gob")
}

func (lib *Library) loadGobCache() map[string]cachedEntry {
	p := lib.gobCachePath()
	if p == "" {
		return nil
	}
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	var m map[string]cachedEntry
	if err := gob.NewDecoder(f).Decode(&m); err != nil {
		return nil
	}
	return m
}

func (lib *Library) saveGobCache(m map[string]cachedEntry) error {
	p := lib.gobCachePath()
	if p == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d", p, os.Getpid())
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if err := gob.NewEncoder(f).Encode(m); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, p)
}
