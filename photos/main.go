package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"photos/internal/catalog"
	"photos/internal/db"
	"photos/internal/organize"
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
  photos [scan] [flags]     Scan a directory for duplicates, edits, crops, and dates
  photos organize [flags]   Build ~/Pictures/organized/ from catalog.tsv
  photos add [flags]        Incrementally add new photos from another drive into ~/Pictures/organized/`)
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
	fmt.Printf("  Skipped exact dupes   : %d\n", s.SkippedDupes)
	fmt.Printf("  Skipped already known : %d\n", s.SkippedKnown)
	fmt.Printf("  Filename collisions   : %d\n", s.Collisions)
	fmt.Printf("  EXIF mtimes applied   : %d\n", s.MtimesSet)
	fmt.Printf("  Total copied size     : %.1f GB\n", float64(s.TotalBytes)/(1024*1024*1024))
	fmt.Printf("  Errors                : %d\n", s.Errors)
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
