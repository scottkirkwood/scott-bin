package ui

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"photos/internal/imgedit"
)

// ThumbCache generates and caches oriented JPEG thumbnails on disk under CacheDir/thumbs.
type ThumbCache struct {
	Dir string
	sem chan struct{}
}

// NewThumbCache creates a disk-backed thumbnail cache with bounded decode concurrency.
func NewThumbCache(cacheDir string) *ThumbCache {
	workers := runtime.NumCPU()
	if workers < 2 {
		workers = 2
	}
	return &ThumbCache{
		Dir: filepath.Join(cacheDir, "thumbs"),
		sem: make(chan struct{}, workers),
	}
}

// GetOrCreate returns JPEG thumbnail bytes for absPath (oriented upright, fitted within maxDim).
func (tc *ThumbCache) GetOrCreate(ctx context.Context, absPath string, maxDim int) ([]byte, error) {
	if maxDim < 64 {
		maxDim = 64
	}
	if maxDim > 1200 {
		maxDim = 1200
	}

	st, err := os.Stat(absPath)
	if err != nil {
		return nil, err
	}

	key := fmt.Sprintf("v1|%s|%d|%d|%d", absPath, maxDim, st.Size(), st.ModTime().UnixNano())
	sum := sha1.Sum([]byte(key))
	hexKey := hex.EncodeToString(sum[:])

	var cacheFile string
	if tc.Dir != "" {
		cacheFile = filepath.Join(tc.Dir, hexKey[:2], hexKey+".jpg")
		if cached, rErr := os.ReadFile(cacheFile); rErr == nil && len(cached) > 0 {
			return cached, nil
		}
	}

	// Acquire decode slot, aborting early if the browser aborted the request while scrolling.
	select {
	case tc.sem <- struct{}{}:
		defer func() { <-tc.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	img, _, err := imgedit.DecodeOrientedJPEG(absPath)
	if err != nil {
		return nil, err
	}
	thumbBytes, err := imgedit.MakeThumbnail(img, maxDim)
	if err != nil {
		return nil, err
	}

	if cacheFile != "" {
		if mkErr := os.MkdirAll(filepath.Dir(cacheFile), 0o755); mkErr == nil {
			tmp := fmt.Sprintf("%s.tmp.%d", cacheFile, os.Getpid())
			if wErr := os.WriteFile(tmp, thumbBytes, 0o644); wErr == nil {
				_ = os.Rename(tmp, cacheFile)
			}
		}
	}
	return thumbBytes, nil
}
