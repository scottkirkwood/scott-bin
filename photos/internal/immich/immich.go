package immich

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ArchiveOptions configures archiving info-tagged photos in Immich.
type ArchiveOptions struct {
	TriageTSV    string
	ImmichURL    string
	APIKey       string
	MountPrefix  string // e.g. "/mnt/organized"
	DryRun       bool
}

// ArchiveStats summarizes an Immich archive sync run.
type ArchiveStats struct {
	InfoPaths       int
	MatchedAssets   int
	AlreadyArchived int
	ArchivedNow     int
	NotFound        int
	Errors          int
}

// ArchiveInfoPhotos reads triage.tsv for category=="info" and sets visibility="archive" in Immich.
func ArchiveInfoPhotos(opts ArchiveOptions) (ArchiveStats, error) {
	if opts.ImmichURL == "" {
		opts.ImmichURL = "http://localhost:2283"
	}
	if opts.MountPrefix == "" {
		opts.MountPrefix = "/mnt/organized"
	}

	paths, err := loadInfoPaths(opts.TriageTSV)
	if err != nil {
		return ArchiveStats{}, err
	}

	var stats ArchiveStats
	stats.InfoPaths = len(paths)
	if len(paths) == 0 {
		return stats, nil
	}

	client := &http.Client{Timeout: 30 * time.Second}
	baseURL := strings.TrimRight(opts.ImmichURL, "/")

	var toArchive []string
	for _, rel := range paths {
		containerPath := path.Join(opts.MountPrefix, rel)
		assetID, isArchived, found, err := findAssetByPath(client, baseURL, opts.APIKey, containerPath)
		if err != nil {
			stats.Errors++
			fmt.Fprintf(os.Stderr, "immich search error for %s: %v\n", rel, err)
			continue
		}
		if !found {
			stats.NotFound++
			continue
		}
		stats.MatchedAssets++
		if isArchived {
			stats.AlreadyArchived++
			continue
		}
		toArchive = append(toArchive, assetID)
	}

	if len(toArchive) == 0 || opts.DryRun {
		if opts.DryRun {
			stats.ArchivedNow = len(toArchive)
		}
		return stats, nil
	}

	// Batch archive in chunks of 100.
	for i := 0; i < len(toArchive); i += 100 {
		end := i + 100
		if end > len(toArchive) {
			end = len(toArchive)
		}
		if err := setVisibilityArchive(client, baseURL, opts.APIKey, toArchive[i:end]); err != nil {
			stats.Errors++
			fmt.Fprintf(os.Stderr, "immich archive error: %v\n", err)
		} else {
			stats.ArchivedNow += end - i
		}
	}

	return stats, nil
}

func loadInfoPaths(tsvPath string) ([]string, error) {
	f, err := os.Open(tsvPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "rel_path\t") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) >= 2 && cols[1] == "info" {
			out = append(out, cols[0])
		}
	}
	return out, sc.Err()
}

type searchResp struct {
	Assets struct {
		Items []struct {
			ID           string `json:"id"`
			OriginalPath string `json:"originalPath"`
			IsArchived   bool   `json:"isArchived"`
			Visibility   string `json:"visibility"`
		} `json:"items"`
	} `json:"assets"`
}

func findAssetByPath(client *http.Client, baseURL, apiKey, containerPath string) (id string, archived bool, found bool, err error) {
	body, _ := json.Marshal(map[string]any{
		"originalPath": containerPath,
		"withArchived": true,
	})
	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/search/metadata", bytes.NewReader(body))
	if err != nil {
		return "", false, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", apiKey)

	resp, err := client.Do(req)
	if err != nil {
		return "", false, false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", false, false, fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}

	var sr searchResp
	if err := json.NewDecoder(resp.Body).Decode(&sr); err != nil {
		return "", false, false, err
	}
	for _, it := range sr.Assets.Items {
		if it.OriginalPath == containerPath {
			isArch := it.IsArchived || it.Visibility == "archive"
			return it.ID, isArch, true, nil
		}
	}
	return "", false, false, nil
}

func setVisibilityArchive(client *http.Client, baseURL, apiKey string, ids []string) error {
	body, _ := json.Marshal(map[string]any{
		"ids":        ids,
		"visibility": "archive",
	})
	req, err := http.NewRequest(http.MethodPut, baseURL+"/api/assets", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", apiKey)

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// AlbumOptions configures creating/updating Immich albums from XMP Album|* tags.
type AlbumOptions struct {
	OrganizedRoot string
	ImmichURL     string
	APIKey        string
	MountPrefix   string
	DryRun        bool
}

// AlbumStats summarizes an immich-albums run.
type AlbumStats struct {
	AlbumsFound   int
	AlbumsCreated int
	AssetsQueued  int
	AssetsAdded   int
	NotFound      int
	Errors        int
}

var reAlbumTag = regexp.MustCompile(`<rdf:li>Album\|([^<]+)</rdf:li>`)

// SyncAlbums reads Album|<name> tags from .xmp sidecars in OrganizedRoot and creates/populates Immich albums.
func SyncAlbums(opts AlbumOptions) (AlbumStats, error) {
	if opts.ImmichURL == "" {
		opts.ImmichURL = "http://localhost:2283"
	}
	if opts.MountPrefix == "" {
		opts.MountPrefix = "/mnt/organized"
	}

	byAlbum := make(map[string][]string)
	err := filepath.WalkDir(opts.OrganizedRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".xmp") {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		matches := reAlbumTag.FindAllStringSubmatch(string(data), -1)
		if len(matches) == 0 {
			return nil
		}
		mediaPath := strings.TrimSuffix(p, ".xmp")
		rel, err := filepath.Rel(opts.OrganizedRoot, mediaPath)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		seenAlbum := make(map[string]bool)
		for _, m := range matches {
			name := xmlUnescapeBasic(strings.TrimSpace(m[1]))
			if name == "" || seenAlbum[name] {
				continue
			}
			seenAlbum[name] = true
			byAlbum[name] = append(byAlbum[name], relSlash)
		}
		return nil
	})
	if err != nil {
		return AlbumStats{}, err
	}

	var stats AlbumStats
	stats.AlbumsFound = len(byAlbum)
	if len(byAlbum) == 0 {
		return stats, nil
	}

	albumNames := make([]string, 0, len(byAlbum))
	for name := range byAlbum {
		albumNames = append(albumNames, name)
	}
	sort.Strings(albumNames)

	if opts.DryRun {
		for _, name := range albumNames {
			rels := byAlbum[name]
			stats.AssetsQueued += len(rels)
			fmt.Printf("  [dry-run] album %q (%d photos)\n", name, len(rels))
		}
		return stats, nil
	}

	client := &http.Client{Timeout: 30 * time.Second}
	baseURL := strings.TrimRight(opts.ImmichURL, "/")

	existingAlbums, err := listAlbums(client, baseURL, opts.APIKey)
	if err != nil {
		return stats, err
	}

	for _, name := range albumNames {
		rels := byAlbum[name]
		albumID, ok := existingAlbums[name]
		if !ok {
			id, err := createAlbum(client, baseURL, opts.APIKey, name)
			if err != nil {
				stats.Errors++
				fmt.Fprintf(os.Stderr, "error creating album %q: %v\n", name, err)
				continue
			}
			albumID = id
			existingAlbums[name] = id
			stats.AlbumsCreated++
		}

		var assetIDs []string
		for _, rel := range rels {
			containerPath := path.Join(opts.MountPrefix, rel)
			id, _, found, err := findAssetByPath(client, baseURL, opts.APIKey, containerPath)
			if err != nil {
				stats.Errors++
				continue
			}
			if !found {
				stats.NotFound++
				continue
			}
			assetIDs = append(assetIDs, id)
		}
		stats.AssetsQueued += len(assetIDs)

		for i := 0; i < len(assetIDs); i += 100 {
			end := i + 100
			if end > len(assetIDs) {
				end = len(assetIDs)
			}
			added, err := addAssetsToAlbum(client, baseURL, opts.APIKey, albumID, assetIDs[i:end])
			if err != nil {
				stats.Errors++
				fmt.Fprintf(os.Stderr, "error adding assets to %q: %v\n", name, err)
			} else {
				stats.AssetsAdded += added
			}
		}
		fmt.Printf("Album %q: %d/%d assets synced\n", name, len(assetIDs), len(rels))
	}

	return stats, nil
}

func xmlUnescapeBasic(s string) string {
	r := strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&apos;", "'")
	return r.Replace(s)
}

func listAlbums(client *http.Client, baseURL, apiKey string) (map[string]string, error) {
	req, err := http.NewRequest(http.MethodGet, baseURL+"/api/albums", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-api-key", apiKey)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("list albums status %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var albums []struct {
		ID        string `json:"id"`
		AlbumName string `json:"albumName"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&albums); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(albums))
	for _, a := range albums {
		out[a.AlbumName] = a.ID
	}
	return out, nil
}

func createAlbum(client *http.Client, baseURL, apiKey, name string) (string, error) {
	body, _ := json.Marshal(map[string]string{"albumName": name})
	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/albums", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", apiKey)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	return out.ID, nil
}

func addAssetsToAlbum(client *http.Client, baseURL, apiKey, albumID string, ids []string) (int, error) {
	body, _ := json.Marshal(map[string]any{"ids": ids})
	req, err := http.NewRequest(http.MethodPut, baseURL+"/api/albums/"+albumID+"/assets", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", apiKey)
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return 0, fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var results []struct {
		Success bool `json:"success"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&results); err != nil {
		return len(ids), nil
	}
	added := 0
	for _, r := range results {
		if r.Success {
			added++
		}
	}
	return added, nil
}
