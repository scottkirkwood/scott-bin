package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"photos/internal/catalog"
	"photos/internal/db"
	"photos/internal/immich"
	"photos/internal/mcp"
	"photos/internal/organize"
	"photos/internal/triage"
	"photos/internal/ui"
)

func main() {
	home, _ := os.UserHomeDir()
	args := os.Args[1:]

	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "scan":
			runScan(home, args[1:])
			return
		case "organize":
			runOrganize(home, args[1:])
			return
		case "add", "import":
			runAdd(home, args[1:])
			return
		case "triage":
			runTriage(home, args[1:])
			return
		case "immich-archive":
			runImmichArchive(home, args[1:])
			return
		case "immich-albums":
			runImmichAlbums(home, args[1:])
			return
		case "mcp":
			runMCP(home, args[1:])
			return
		case "separate":
			runSeparate(home, args[1:])
			return
		case "ui", "view":
			runUI(home, args[1:], false)
			return
		case "serve", "daemon":
			runUI(home, args[1:], true)
			return
		case "help", "-h", "--help":
			printUsage()
			return
		default:
			fmt.Fprintf(os.Stderr, "unknown subcommand %q\n\n", args[0])
			printUsage()
			os.Exit(1)
		}
	}

	runScan(home, args)
}

func printUsage() {
	fmt.Println(`Usage:
  photos [scan] [flags]          Scan a directory for duplicates, edits, crops, and dates
  photos organize [flags]        Build ~/Pictures/organized/ from catalog.tsv
  photos add [flags]             Incrementally add new photos from another drive into ~/Pictures/organized/
  photos triage [flags]          Classify photos with local Ollama vision model & write AI|* XMP tags
  photos immich-archive [flags]  Archive AI|Category|Info photos in Immich so they stay hidden from timeline
  photos immich-albums [flags]   Create/populate Immich albums from XMP Album|* tags
  photos mcp [flags]             Run stdio MCP server for searching the organized photo library
  photos separate [flags]        Move screenshots (and optionally WhatsApp) out of ~/Pictures/organized/
  photos ui [flags]              Open photo viewer/editor UI (reuses running background server if up)
  photos serve [flags]           Run photo UI server continuously in the background (default 127.0.0.1:8787)`)
}

func runScan(home string, args []string) {
	fs := flag.NewFlagSet("scan", flag.ExitOnError)
	defaultRoot := filepath.Join(home, "Pictures", "old-drives")

	root := fs.String("root", defaultRoot, "Root directory to scan for photos")
	tsvOut := fs.String("tsv", "catalog.tsv", "Output path for tab-separated catalog database")
	reportOut := fs.String("report", "duplicates.txt", "Output path for human-readable duplicate report")
	cacheFile := fs.String("cache", "scan_cache.gob", "Optional gob cache file to speed up re-grouping")
	rescan := fs.Bool("rescan", false, "Force full disk rescan even if cache file exists")
	includeVideos := fs.Bool("videos", true, "Include video files for exact-hash deduplication")
	includeThumbs := fs.Bool("include-thumbs", false, "Include Bibble5 catalog thumbs directories")
	workers := fs.Int("workers", runtime.NumCPU(), "Number of concurrent worker goroutines")
	fs.Parse(args)

	absRoot, err := filepath.Abs(expandHome(*root, home))
	if err != nil {
		fmt.Fprintf(os.Stderr, "error resolving root path: %v\n", err)
		os.Exit(1)
	}
	info, err := os.Stat(absRoot)
	if err != nil || !info.IsDir() {
		fmt.Fprintf(os.Stderr, "root directory not accessible: %s\n", absRoot)
		os.Exit(1)
	}

	var groups []catalog.Group
	var stats catalog.Stats

	usedCache := false
	if *cacheFile != "" && !*rescan {
		if items, err := catalog.LoadCache(*cacheFile); err == nil && len(items) > 0 {
			fmt.Printf("Loaded %d cached items from %s; regrouping...\n", len(items), *cacheFile)
			groups, stats = catalog.Regroup(items)
			usedCache = true
		}
	}

	if !usedCache {
		fmt.Printf("Scanning %s (%d workers)...\n", absRoot, *workers)
		var items []*catalog.Item
		items, groups, stats, err = catalog.Run(catalog.Options{
			Root:          absRoot,
			IncludeVideos: *includeVideos,
			IncludeThumbs: *includeThumbs,
			Workers:       *workers,
			ProgressFn: func(done, total int) {
				fmt.Printf("\r  processed %d / %d files...", done, total)
			},
		})
		fmt.Println()
		if err != nil {
			fmt.Fprintf(os.Stderr, "scan failed: %v\n", err)
			os.Exit(1)
		}
		if *cacheFile != "" {
			if err := catalog.SaveCache(*cacheFile, items); err != nil {
				fmt.Fprintf(os.Stderr, "warning: failed saving cache %s: %v\n", *cacheFile, err)
			}
		}
	}

	if err := db.WriteTSV(*tsvOut, groups); err != nil {
		fmt.Fprintf(os.Stderr, "failed writing TSV %s: %v\n", *tsvOut, err)
		os.Exit(1)
	}
	if err := db.WriteReport(*reportOut, absRoot, groups, stats); err != nil {
		fmt.Fprintf(os.Stderr, "failed writing report %s: %v\n", *reportOut, err)
		os.Exit(1)
	}

	fmt.Printf("Done in %s.\n", stats.Duration.Round(1e6))
	fmt.Printf("  Media files: %d (photos: %d, videos: %d, errors: %d)\n",
		stats.TotalFiles, stats.PhotoFiles, stats.VideoFiles, stats.ErrorFiles)
	fmt.Printf("  Duplicate/variant groups: %d (exact: %d, edited: %d, crops: %d)\n",
		stats.DuplicateGroups, stats.ExactDupeFiles, stats.PerceptualEditFile, stats.CropFiles)
	fmt.Printf("  Unique items: %d\n", stats.UniqueGroups)
	fmt.Printf("  Suspicious dates: %d (GoPro possible resets: %d)\n",
		stats.SuspiciousDates, stats.GoProResetDates)
	fmt.Printf("  Reclaimable space: %.1f MB\n", float64(stats.ReclaimableBytes)/(1024*1024))
	fmt.Printf("  Wrote: %s and %s\n", *reportOut, *tsvOut)
}

func runOrganize(home string, args []string) {
	fs := flag.NewFlagSet("organize", flag.ExitOnError)
	catalogPath := fs.String("catalog", "catalog.tsv", "Path to catalog.tsv produced by scan")
	srcRoot := fs.String("src", filepath.Join(home, "Pictures", "old-drives"), "Source root directory")
	destRoot := fs.String("dest", filepath.Join(home, "Pictures", "organized"), "Destination organized directory")
	dryRun := fs.Bool("dry-run", false, "Preview actions without copying files")
	includeEdits := fs.Bool("edits", true, "Copy EDITED and CROP variants into edits/ subfolders")
	fs.Parse(args)

	src := expandHome(*srcRoot, home)
	dest := expandHome(*destRoot, home)

	fmt.Printf("Organizing from %s -> %s (dry-run=%v, edits=%v)...\n", src, dest, *dryRun, *includeEdits)
	stats, err := organize.BuildFromCatalog(organize.OrganizeOptions{
		CatalogPath:  *catalogPath,
		SrcRoot:      src,
		DestRoot:     dest,
		DryRun:       *dryRun,
		IncludeEdits: *includeEdits,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "organize failed: %v\n", err)
		os.Exit(1)
	}
	printOrganizeStats(stats)
}

func runAdd(home string, args []string) {
	fs := flag.NewFlagSet("add", flag.ExitOnError)
	srcRoot := fs.String("src", "", "New drive or folder to import from (required)")
	destRoot := fs.String("dest", filepath.Join(home, "Pictures", "organized"), "Existing organized library directory")
	dryRun := fs.Bool("dry-run", false, "Preview additions without copying files")
	includeVideos := fs.Bool("videos", true, "Include video files")
	includeEdits := fs.Bool("edits", true, "Include edited/cropped variants")
	workers := fs.Int("workers", runtime.NumCPU(), "Number of concurrent worker goroutines")
	fs.Parse(args)

	if *srcRoot == "" {
		fmt.Fprintln(os.Stderr, "error: --src is required for 'photos add'")
		os.Exit(1)
	}

	src := expandHome(*srcRoot, home)
	dest := expandHome(*destRoot, home)

	fmt.Printf("Adding new media from %s -> %s (dry-run=%v)...\n", src, dest, *dryRun)
	stats, err := organize.AddFromSource(organize.AddOptions{
		SrcRoot:       src,
		DestRoot:      dest,
		DryRun:        *dryRun,
		IncludeVideos: *includeVideos,
		IncludeEdits:  *includeEdits,
		Workers:       *workers,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "add failed: %v\n", err)
		os.Exit(1)
	}
	printOrganizeStats(stats)
}

func printOrganizeStats(s organize.OrganizeStats) {
	fmt.Printf("Done.\n")
	fmt.Printf("  Copied masters/unique : %d\n", s.CopiedMasters)
	fmt.Printf("  Copied edits/crops    : %d\n", s.CopiedEdits)
	fmt.Printf("  Copied .xmp sidecars  : %d\n", s.CopiedXMPs)
	fmt.Printf("  Takeout XMPs merged   : %d\n", s.MergedXMPs)
	fmt.Printf("  Skipped exact dupes   : %d\n", s.SkippedDupes)
	fmt.Printf("  Skipped already known : %d\n", s.SkippedKnown)
	fmt.Printf("  Filename collisions   : %d\n", s.Collisions)
	fmt.Printf("  EXIF mtimes applied   : %d\n", s.MtimesSet)
	fmt.Printf("  Total copied size     : %.1f GB\n", float64(s.TotalBytes)/(1024*1024*1024))
	fmt.Printf("  Errors                : %d\n", s.Errors)
}

func runTriage(home string, args []string) {
	fs := flag.NewFlagSet("triage", flag.ExitOnError)
	root := fs.String("root", filepath.Join(home, "Pictures", "organized"), "Root directory to triage")
	outTSV := fs.String("out", "triage.tsv", "Resumable output TSV file")
	ollamaURL := fs.String("ollama", "http://localhost:11434", "Ollama API base URL")
	model := fs.String("model", "qwen2.5vl:7b", "Ollama vision model name")
	limit := fs.Int("limit", 0, "Max photos to process in this run (0 = all)")
	includeEdits := fs.Bool("edits", false, "Also triage edits/ subfolders")
	writeXMP := fs.Bool("xmp", true, "Merge AI|* tags into .xmp sidecars")
	autoRotate := fs.Bool("auto-rotate", true, "Losslessly rotate JPEGs in-place via EXIF Orientation when rotation is needed")
	dryRun := fs.Bool("dry-run", false, "Print classifications without writing triage.tsv or .xmp")
	fs.Parse(args)

	stats, err := triage.Run(triage.Options{
		Root:         expandHome(*root, home),
		OutTSV:       *outTSV,
		OllamaURL:    *ollamaURL,
		Model:        *model,
		Limit:        *limit,
		IncludeEdits: *includeEdits,
		DryRun:       *dryRun,
		WriteXMP:     *writeXMP,
		AutoRotate:   *autoRotate,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "triage failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Triage done: processed=%d skipped_done=%d delete=%d info=%d parking=%d rotate=%d rotated_in_place=%d highlights=%d errors=%d\n",
		stats.Processed, stats.SkippedDone, stats.DeleteFlag, stats.InfoFlag, stats.ParkingFlag, stats.RotateFlag, stats.RotatedInPlace, stats.Highlights, stats.Errors)
}

func runImmichArchive(home string, args []string) {
	fs := flag.NewFlagSet("immich-archive", flag.ExitOnError)
	triageTSV := fs.String("triage", filepath.Join(home, "Pictures", "organized", "triage.tsv"), "Path to triage.tsv")
	immichURL := fs.String("url", "http://localhost:2283", "Immich server URL")
	apiKey := fs.String("key", os.Getenv("IMMICH_API_KEY"), "Immich API key (or set IMMICH_API_KEY)")
	mountPrefix := fs.String("mount", "/mnt/organized", "Container mount path for organized library")
	dryRun := fs.Bool("dry-run", false, "Preview without modifying Immich")
	fs.Parse(args)

	if *apiKey == "" {
		fmt.Fprintln(os.Stderr, "error: --key (or IMMICH_API_KEY) is required")
		os.Exit(1)
	}
	stats, err := immich.ArchiveInfoPhotos(immich.ArchiveOptions{
		TriageTSV:   expandHome(*triageTSV, home),
		ImmichURL:   *immichURL,
		APIKey:      *apiKey,
		MountPrefix: *mountPrefix,
		DryRun:      *dryRun,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "immich-archive failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Immich archive done: info_paths=%d matched=%d already_archived=%d archived_now=%d not_found=%d errors=%d\n",
		stats.InfoPaths, stats.MatchedAssets, stats.AlreadyArchived, stats.ArchivedNow, stats.NotFound, stats.Errors)
}

func runImmichAlbums(home string, args []string) {
	fs := flag.NewFlagSet("immich-albums", flag.ExitOnError)
	root := fs.String("root", filepath.Join(home, "Pictures", "organized"), "Organized library root")
	immichURL := fs.String("url", "http://localhost:2283", "Immich server URL")
	apiKey := fs.String("key", os.Getenv("IMMICH_API_KEY"), "Immich API key (or set IMMICH_API_KEY)")
	mountPrefix := fs.String("mount", "/mnt/organized", "Container mount path for organized library")
	dryRun := fs.Bool("dry-run", false, "Preview albums without calling Immich API")
	fs.Parse(args)

	if !*dryRun && *apiKey == "" {
		fmt.Fprintln(os.Stderr, "error: --key (or IMMICH_API_KEY) is required unless --dry-run is set")
		os.Exit(1)
	}
	stats, err := immich.SyncAlbums(immich.AlbumOptions{
		OrganizedRoot: expandHome(*root, home),
		ImmichURL:     *immichURL,
		APIKey:        *apiKey,
		MountPrefix:   *mountPrefix,
		DryRun:        *dryRun,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "immich-albums failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Immich albums done: albums_found=%d created=%d queued=%d added=%d not_found=%d errors=%d\n",
		stats.AlbumsFound, stats.AlbumsCreated, stats.AssetsQueued, stats.AssetsAdded, stats.NotFound, stats.Errors)
}

func runMCP(home string, args []string) {
	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	root := fs.String("root", filepath.Join(home, "Pictures", "organized"), "Organized photo library root containing catalog.tsv and triage.tsv")
	fs.Parse(args)

	if err := mcp.ServeStdio(expandHome(*root, home), os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "mcp server error: %v\n", err)
		os.Exit(1)
	}
}

func runSeparate(home string, args []string) {
	fs := flag.NewFlagSet("separate", flag.ExitOnError)
	root := fs.String("root", filepath.Join(home, "Pictures", "organized"), "Organized photo library root")
	screenshotsDir := fs.String("screenshots", filepath.Join(home, "Pictures", "screenshots"), "Destination for screenshots (empty to skip)")
	whatsappDir := fs.String("whatsapp", "", "Optional destination for WhatsApp media (e.g. ~/Pictures/whatsapp)")
	dryRun := fs.Bool("dry-run", false, "Preview moves without modifying files")
	fs.Parse(args)

	sDir := ""
	if *screenshotsDir != "" {
		sDir = expandHome(*screenshotsDir, home)
	}
	wDir := ""
	if *whatsappDir != "" {
		wDir = expandHome(*whatsappDir, home)
	}

	stats, err := organize.SeparateMedia(organize.SeparateOptions{
		OrganizedRoot:  expandHome(*root, home),
		ScreenshotsDir: sDir,
		WhatsAppDir:    wDir,
		DryRun:         *dryRun,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "separate failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Separate done (dry-run=%v): screenshots=%d whatsapp=%d xmps=%d errors=%d\n",
		*dryRun, stats.MovedScreenshots, stats.MovedWhatsApp, stats.MovedXMPs, stats.Errors)
}

func runUI(home string, args []string, daemonMode bool) {
	cmdName := "ui"
	if daemonMode {
		cmdName = "serve"
	}
	fs := flag.NewFlagSet(cmdName, flag.ExitOnError)
	root := fs.String("root", filepath.Join(home, "Pictures", "organized"), "Photo library root directory")
	originals := fs.String("originals", filepath.Join(home, "Pictures", "originals"), "Directory to stash untouched originals before lossy edits")
	trash := fs.String("trash", filepath.Join(home, "Pictures", "trash"), "Directory to stash trashed photos (x to delete, u to undo)")
	cacheDir := fs.String("cache", filepath.Join(home, ".cache", "photos-ui"), "Disk cache directory for thumbnails and index")
	addr := fs.String("addr", "127.0.0.1:8787", "Local listen address")
	noOpen := fs.Bool("no-open", daemonMode, "Do not auto-launch local chromeless browser window")
	persist := fs.Bool("persist", daemonMode, "Keep local server running after the app window is closed")
	fs.Parse(args)

	if !daemonMode && *addr != "" && !strings.HasSuffix(*addr, ":0") {
		url := "http://" + *addr
		if isUIHealthOK(url) {
			fmt.Printf("Photos UI server already running at %s\n", url)
			if !*noOpen {
				if err := ui.LaunchAppWindow(url); err != nil {
					fmt.Fprintf(os.Stderr, "warning: could not launch app window (%v); open %s manually\n", err, url)
				}
			}
			return
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := ui.NewServer(ui.Options{
		LibraryRoot:   expandHome(*root, home),
		OriginalsRoot: expandHome(*originals, home),
		TrashRoot:     expandHome(*trash, home),
		CacheDir:      expandHome(*cacheDir, home),
		Addr:          *addr,
		NoOpen:        *noOpen,
		Persist:       *persist,
	})
	if err := srv.Run(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "photos %s error: %v\n", cmdName, err)
		os.Exit(1)
	}
}

func isUIHealthOK(baseURL string) bool {
	client := &http.Client{Timeout: 300 * time.Millisecond}
	resp, err := client.Get(strings.TrimRight(baseURL, "/") + "/api/health")
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func expandHome(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}
