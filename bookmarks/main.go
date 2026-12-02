package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
)

func main() {
	inputPath := flag.String("in", "bookmarks.html", "input Netscape bookmarks HTML file")
	outputPath := flag.String("out", "", "output cleaned bookmarks HTML file (if empty, only analyzes)")
	reportPath := flag.String("report", "", "optional path to write JSON check report")
	concurrency := flag.Int("concurrency", 20, "number of concurrent link-check workers")
	timeout := flag.Duration("timeout", 10*time.Second, "per-request timeout")
	removeBroken := flag.Bool("remove-broken", true, "remove broken links when writing -out")
	removeDupes := flag.Bool("remove-dupes", true, "remove duplicate URLs (keeping first) when writing -out")
	removeEmpty := flag.Bool("remove-empty", true, "remove empty folders when writing -out")
	reorganize := flag.Bool("reorganize", true, "reorganize and consolidate folders when writing -out")
	upgradeHTTPS := flag.Bool("upgrade-https", true, "upgrade http:// links to https:// when redirected to same host+path")
	flag.Parse()

	f, err := os.Open(*inputPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error opening %s: %v\n", *inputPath, err)
		os.Exit(1)
	}
	doc, err := ParseBookmarks(f)
	f.Close()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error parsing %s: %v\n", *inputPath, err)
		os.Exit(1)
	}

	folders, bookmarks := doc.Stats()
	fmt.Printf("Loaded %s: %d folders, %d bookmarks\n\n", *inputPath, folders, bookmarks)

	fmt.Println("=== Folder Structure ===")
	printFolderTree(doc.Root, 0)
	fmt.Println()

	// Find duplicates.
	seen := make(map[string]string) // normalized URL -> first path/title
	var dupes []string
	doc.Walk(func(path []string, n *Node) {
		if n.IsFolder {
			return
		}
		norm := NormalizeURL(n.URL)
		loc := strings.Join(path, "/") + " :: " + n.Title
		if first, ok := seen[norm]; ok {
			dupes = append(dupes, fmt.Sprintf("  %s (%s)\n    first seen at: %s", loc, n.URL, first))
		} else {
			seen[norm] = loc
		}
	})
	fmt.Printf("=== Duplicates (%d) ===\n", len(dupes))
	for _, d := range dupes {
		fmt.Println(d)
	}
	fmt.Println()

	// Check links.
	fmt.Printf("Checking %d links (concurrency=%d, timeout=%s)...\n", bookmarks, *concurrency, *timeout)
	checker := NewChecker(*concurrency, *timeout)
	results := checker.CheckAll(context.Background(), doc)

	var okCount, blockedCount, brokenCount, skippedCount int
	var brokenList, blockedList []CheckResult
	for _, r := range results {
		switch r.Status {
		case StatusOK:
			okCount++
		case StatusBlocked:
			blockedCount++
			blockedList = append(blockedList, r)
		case StatusBroken:
			brokenCount++
			brokenList = append(brokenList, r)
		case StatusSkipped:
			skippedCount++
		}
	}

	fmt.Printf("\n=== Link Check Summary ===\n")
	fmt.Printf("  OK:      %d\n", okCount)
	fmt.Printf("  Blocked: %d (401/403/429 — likely bot protection)\n", blockedCount)
	fmt.Printf("  Broken:  %d\n", brokenCount)
	fmt.Printf("  Skipped: %d (non-HTTP)\n\n", skippedCount)

	if len(brokenList) > 0 {
		fmt.Printf("=== Broken Links (%d) ===\n", len(brokenList))
		for _, r := range brokenList {
			if r.StatusCode > 0 {
				fmt.Printf("  [HTTP %d] %s | %s -> %s\n", r.StatusCode, r.Path, r.Title, r.URL)
			} else {
				fmt.Printf("  [ERR] %s | %s -> %s (%s)\n", r.Path, r.Title, r.URL, r.Err)
			}
		}
		fmt.Println()
	}

	if len(blockedList) > 0 {
		fmt.Printf("=== Blocked Links (%d) ===\n", len(blockedList))
		for _, r := range blockedList {
			fmt.Printf("  [HTTP %d] %s | %s -> %s\n", r.StatusCode, r.Path, r.Title, r.URL)
		}
		fmt.Println()
	}

	if *reportPath != "" {
		rf, err := os.Create(*reportPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error creating report %s: %v\n", *reportPath, err)
			os.Exit(1)
		}
		enc := json.NewEncoder(rf)
		enc.SetIndent("", "  ")
		if err := enc.Encode(results); err != nil {
			rf.Close()
			fmt.Fprintf(os.Stderr, "error writing report: %v\n", err)
			os.Exit(1)
		}
		rf.Close()
		fmt.Printf("Wrote detailed report to %s\n", *reportPath)
	}

	if *outputPath != "" {
		brokenSet := make(map[string]bool)
		if *removeBroken {
			for _, r := range brokenList {
				brokenSet[r.URL] = true
			}
		}
		httpsUpgrades := make(map[string]string)
		if *upgradeHTTPS {
			for _, r := range results {
				if r.Status == StatusOK && strings.HasPrefix(r.URL, "http://") && strings.HasPrefix(r.FinalURL, "https://") {
					if strings.TrimPrefix(r.URL, "http://") == strings.TrimPrefix(r.FinalURL, "https://") {
						httpsUpgrades[r.URL] = r.FinalURL
					}
				}
			}
		}
		if *reorganize {
			Reorganize(doc, DefaultReorganizeOptions())
		}
		removedBroken, removedDupes, upgraded := cleanDoc(doc, brokenSet, httpsUpgrades, *removeDupes, *removeEmpty)
		outF, err := os.Create(*outputPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error creating %s: %v\n", *outputPath, err)
			os.Exit(1)
		}
		if err := doc.WriteHTML(outF); err != nil {
			outF.Close()
			fmt.Fprintf(os.Stderr, "error writing %s: %v\n", *outputPath, err)
			os.Exit(1)
		}
		outF.Close()
		newFolders, newBookmarks := doc.Stats()
		fmt.Printf("\n=== Cleaned Output (%s) ===\n", *outputPath)
		fmt.Printf("Result: %d folders, %d bookmarks (removed %d broken, %d duplicates; upgraded %d to HTTPS)\n\n",
			newFolders, newBookmarks, removedBroken, removedDupes, upgraded)
		fmt.Println("=== New Folder Structure ===")
		printFolderTree(doc.Root, 0)
	}
}

func printFolderTree(folder *Node, depth int) {
	for _, child := range folder.Children {
		if child.IsFolder {
			direct := 0
			for _, gc := range child.Children {
				if !gc.IsFolder {
					direct++
				}
			}
			fmt.Printf("%s- %s (%d links)\n", strings.Repeat("  ", depth), child.Title, direct)
			printFolderTree(child, depth+1)
		}
	}
}

func cleanDoc(doc *BookmarkDoc, brokenURLs map[string]bool, httpsUpgrades map[string]string, removeDupes, removeEmpty bool) (removedBroken, removedDupes, upgraded int) {
	seen := make(map[string]bool)
	var filter func(folder *Node)
	filter = func(folder *Node) {
		kept := make([]*Node, 0, len(folder.Children))
		for _, child := range folder.Children {
			if child.IsFolder {
				filter(child)
				if removeEmpty && len(child.Children) == 0 {
					continue
				}
				kept = append(kept, child)
			} else {
				if brokenURLs[child.URL] {
					removedBroken++
					continue
				}
				if newURL, ok := httpsUpgrades[child.URL]; ok {
					child.URL = newURL
					upgraded++
				}
				if removeDupes {
					norm := NormalizeURL(child.URL)
					if seen[norm] {
						removedDupes++
						continue
					}
					seen[norm] = true
				}
				kept = append(kept, child)
			}
		}
		folder.Children = kept
	}
	filter(doc.Root)
	return removedBroken, removedDupes, upgraded
}
