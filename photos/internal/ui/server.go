package ui

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"photos/internal/exif"
	"photos/internal/imgedit"
	"photos/internal/xmp"
)

//go:embed web/*
var webEmbedFS embed.FS

// Options configures the local Photos UI server.
type Options struct {
	LibraryRoot   string
	OriginalsRoot string
	TrashRoot     string
	CacheDir      string
	Addr          string // e.g. "127.0.0.1:0"
	NoOpen        bool   // do not launch google-chrome --app
	Persist       bool   // keep server alive even after all app windows close
}

// Server serves the local Web Components UI and JSON/image APIs.
type Server struct {
	Lib     *Library
	Thumbs  *ThumbCache
	Opts    Options
	mux     *http.ServeMux
	closeCh chan struct{}

	clientMu      sync.Mutex
	activeClients int
	everConnected bool
	shutdownTimer *time.Timer
	closed        atomic.Bool
}

// NewServer initializes a Server and registers all HTTP routes.
func NewServer(opts Options) *Server {
	lib := NewLibrary(opts.LibraryRoot, opts.OriginalsRoot, opts.TrashRoot, opts.CacheDir)
	tc := NewThumbCache(opts.CacheDir)
	s := &Server{
		Lib:     lib,
		Thumbs:  tc,
		Opts:    opts,
		mux:     http.NewServeMux(),
		closeCh: make(chan struct{}),
	}
	s.registerRoutes()
	return s
}

// Handler returns the root HTTP handler (useful for httptest in unit tests).
func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) registerRoutes() {
	webSub, err := fs.Sub(webEmbedFS, "web")
	if err != nil {
		panic(err)
	}
	fileServer := http.FileServer(http.FS(webSub))

	s.mux.HandleFunc("/api/health", s.handleHealth)
	s.mux.HandleFunc("/api/photos", s.handlePhotos)
	s.mux.HandleFunc("/api/thumb", s.handleThumb)
	s.mux.HandleFunc("/api/image", s.handleImage)
	s.mux.HandleFunc("/api/rotate", s.handleRotate)
	s.mux.HandleFunc("/api/metadata", s.handleMetadata)
	s.mux.HandleFunc("/api/edit", s.handleEdit)
	s.mux.HandleFunc("/api/revert", s.handleRevert)
	s.mux.HandleFunc("/api/trash", s.handleTrash)
	s.mux.HandleFunc("/api/untrash", s.handleUntrash)
	s.mux.HandleFunc("/api/open-external", s.handleOpenExternal)
	s.mux.HandleFunc("/api/events", s.handleEvents)
	s.mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		fileServer.ServeHTTP(w, r)
	}))
}

// Run scans the library, starts listening on Opts.Addr, optionally opens a local chromeless app window,
// and blocks until ctx is canceled or the app window closes.
func (s *Server) Run(ctx context.Context) error {
	count, dur, err := s.Lib.Scan()
	if err != nil {
		return err
	}
	fmt.Printf("Indexed %d JPEG photos from %s in %s\n", count, s.Lib.Root, dur.Round(time.Millisecond))
	fmt.Printf("Originals vault: %s | Trash vault: %s\n", s.Lib.OriginalsRoot, s.Lib.TrashRoot)

	addr := s.Opts.Addr
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	url := "http://" + ln.Addr().String()
	fmt.Printf("Photos UI running locally at %s\n", url)

	httpSrv := &http.Server{
		Handler:           s.mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if srvErr := httpSrv.Serve(ln); srvErr != nil && !errors.Is(srvErr, http.ErrServerClosed) {
			errCh <- srvErr
		}
		close(errCh)
	}()

	if !s.Opts.NoOpen {
		if launchErr := launchAppWindow(url); launchErr != nil {
			fmt.Fprintf(os.Stderr, "warning: could not launch app window automatically (%v); open %s manually\n", launchErr, url)
		}
	}

	select {
	case <-ctx.Done():
	case <-s.closeCh:
		fmt.Println("App window closed; shutting down.")
	case srvErr := <-errCh:
		return srvErr
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return httpSrv.Shutdown(shutCtx)
}

func LaunchAppWindow(url string) error {
	return launchAppWindow(url)
}

func launchAppWindow(url string) error {
	for _, bin := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if path, err := exec.LookPath(bin); err == nil {
			cmd := exec.Command(path, "--app="+url, "--new-window")
			return cmd.Start()
		}
	}
	if path, err := exec.LookPath("xdg-open"); err == nil {
		return exec.Command(path, url).Start()
	}
	return errors.New("no browser binary found in PATH")
}

type tagSummary struct {
	Tag   string `json:"tag"`
	Count int    `json:"count"`
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	items, _ := s.Lib.Snapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"count":  len(items),
		"root":   s.Lib.Root,
	})
}

func (s *Server) handlePhotos(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	if r.URL.Query().Get("refresh") == "true" {
		if _, _, err := s.Lib.Scan(); err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("rescan failed: %v", err))
			return
		}
	}

	items, tagMap := s.Lib.Snapshot()
	tags := make([]tagSummary, 0, len(tagMap))
	for t, c := range tagMap {
		tags = append(tags, tagSummary{Tag: t, Count: c})
	}
	sort.Slice(tags, func(i, j int) bool {
		if tags[i].Count != tags[j].Count {
			return tags[i].Count > tags[j].Count
		}
		return tags[i].Tag < tags[j].Tag
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"root":          s.Lib.Root,
		"originalsRoot": s.Lib.OriginalsRoot,
		"trashRoot":     s.Lib.TrashRoot,
		"trashCount":    s.Lib.TrashCount(),
		"count":         len(items),
		"photos":        items,
		"tags":          tags,
	})
}

func (s *Server) resolveSourcePath(relPath, source string) (string, error) {
	switch source {
	case "orig", "original":
		return s.Lib.Vault.OriginalPath(relPath)
	case "trash":
		return s.Lib.Vault.TrashPath(relPath)
	default:
		return s.Lib.Vault.LibraryPath(relPath)
	}
}

func (s *Server) handleThumb(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	rel := r.URL.Query().Get("path")
	source := r.URL.Query().Get("source")
	size := 420
	if szStr := r.URL.Query().Get("size"); szStr != "" {
		if parsed, err := strconv.Atoi(szStr); err == nil && parsed > 0 {
			size = parsed
		}
	}

	abs, err := s.resolveSourcePath(rel, source)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	data, err := s.Thumbs.GetOrCreate(r.Context(), abs, size)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		if os.IsNotExist(err) {
			writeErr(w, http.StatusNotFound, fmt.Sprintf("photo not found: %s", rel))
			return
		}
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("thumbnail error for %s: %v", rel, err))
		return
	}

	if r.URL.Query().Get("v") != "" {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

func (s *Server) handleImage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	rel := r.URL.Query().Get("path")
	source := r.URL.Query().Get("source")
	abs, err := s.resolveSourcePath(rel, source)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, stErr := os.Stat(abs); stErr != nil {
		if os.IsNotExist(stErr) {
			writeErr(w, http.StatusNotFound, fmt.Sprintf("image not found: %s", rel))
			return
		}
		writeErr(w, http.StatusInternalServerError, stErr.Error())
		return
	}
	if r.URL.Query().Get("v") != "" {
		w.Header().Set("Cache-Control", "private, max-age=86400")
	} else {
		w.Header().Set("Cache-Control", "no-store")
	}
	http.ServeFile(w, r, abs)
}

type rotateRequest struct {
	Paths   []string `json:"paths"`
	Degrees int      `json:"degrees"` // 90, 180, or 270 clockwise
}

func (s *Server) handleRotate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req rotateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
		return
	}
	if len(req.Paths) == 0 {
		writeErr(w, http.StatusBadRequest, "paths must not be empty")
		return
	}
	deg := ((req.Degrees % 360) + 360) % 360
	if deg != 90 && deg != 180 && deg != 270 {
		writeErr(w, http.StatusBadRequest, "degrees must be 90, 180, or 270 (or -90)")
		return
	}

	updated := make([]PhotoItem, 0, len(req.Paths))
	for _, rel := range req.Paths {
		abs, err := s.Lib.Vault.LibraryPath(rel)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		newOrient, err := exif.RotateJPEGLossless(abs, deg, true)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("lossless rotate %s failed: %v", rel, err))
			return
		}
		// Keep existing darktable XMP sidecar consistent so darktable doesn't override or double-rotate.
		xmpPath := abs + ".xmp"
		if _, stErr := os.Stat(xmpPath); stErr == nil {
			if uErr := xmp.UpdateFile(xmpPath, xmp.Patch{
				Orientation:        &newOrient,
				ResetDarktableFlip: true,
			}); uErr != nil {
				writeErr(w, http.StatusInternalServerError, fmt.Sprintf("update xmp for %s failed: %v", rel, uErr))
				return
			}
		}
		item, err := s.Lib.RefreshOne(rel)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("refresh %s failed: %v", rel, err))
			return
		}
		updated = append(updated, item)
	}

	writeJSON(w, http.StatusOK, map[string]any{"updated": updated})
}

type metadataRequest struct {
	Paths       []string  `json:"paths"`
	Rating      *int      `json:"rating,omitempty"`
	Description *string   `json:"description,omitempty"`
	SetTags     *[]string `json:"setTags,omitempty"`
	AddTags     []string  `json:"addTags,omitempty"`
	RemoveTags  []string  `json:"removeTags,omitempty"`
}

func (s *Server) handleMetadata(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req metadataRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
		return
	}
	if len(req.Paths) == 0 {
		writeErr(w, http.StatusBadRequest, "paths must not be empty")
		return
	}
	if req.Rating != nil && (*req.Rating < -1 || *req.Rating > 5) {
		writeErr(w, http.StatusBadRequest, "rating must be between -1 and 5")
		return
	}

	patch := xmp.Patch{
		Rating:      req.Rating,
		Description: req.Description,
		SetTags:     req.SetTags,
		AddTags:     req.AddTags,
		RemoveTags:  req.RemoveTags,
	}

	updated := make([]PhotoItem, 0, len(req.Paths))
	for _, rel := range req.Paths {
		abs, err := s.Lib.Vault.LibraryPath(rel)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if _, stErr := os.Stat(abs); stErr != nil {
			writeErr(w, http.StatusNotFound, fmt.Sprintf("photo not found: %s", rel))
			return
		}
		if err := xmp.UpdateFile(abs+".xmp", patch); err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("write XMP for %s failed: %v", rel, err))
			return
		}
		item, err := s.Lib.RefreshOne(rel)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("refresh %s failed: %v", rel, err))
			return
		}
		updated = append(updated, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"updated": updated})
}

type editRequest struct {
	Path       string            `json:"path"`
	Source     string            `json:"source"` // "current" (default) or "original"
	AngleDeg   float64           `json:"angleDeg"`
	Crop       *imgedit.CropRect `json:"crop,omitempty"`
	Brightness float64           `json:"brightness"`
	Contrast   float64           `json:"contrast"`
	Curve      [][2]float64      `json:"curve,omitempty"`
}

func (s *Server) handleEdit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req editRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
		return
	}
	if strings.TrimSpace(req.Path) == "" {
		writeErr(w, http.StatusBadRequest, "path is required")
		return
	}

	libPath, err := s.Lib.Vault.LibraryPath(req.Path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	// Always ensure the untouched original is backed up in OriginalsRoot before mutating pixels.
	origPath, _, err := s.Lib.Vault.EnsureBackedUp(req.Path)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("backup original failed: %v", err))
		return
	}

	srcPath := libPath
	if req.Source == "orig" || req.Source == "original" {
		srcPath = origPath
	}

	srcImg, exifPayload, err := imgedit.DecodeOrientedJPEG(srcPath)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("decode %s failed: %v", req.Path, err))
		return
	}

	outImg, err := imgedit.Apply(srcImg, imgedit.EditParams{
		AngleDeg:   req.AngleDeg,
		Crop:       req.Crop,
		Brightness: req.Brightness,
		Contrast:   req.Contrast,
		Curve:      req.Curve,
		Quality:    95,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("apply edit failed: %v", err))
		return
	}

	if err := imgedit.WriteJPEGWithExif(libPath, outImg, exifPayload, 95); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("save edited JPEG failed: %v", err))
		return
	}

	// Keep darktable XMP geometry consistent (pixels are now upright & cropped).
	xmpPath := libPath + ".xmp"
	if _, stErr := os.Stat(xmpPath); stErr == nil {
		orientOne := 1
		if uErr := xmp.UpdateFile(xmpPath, xmp.Patch{
			Orientation:        &orientOne,
			ResetDarktableFlip: true,
			ResetDarktableCrop: true,
		}); uErr != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("sync XMP after edit failed: %v", uErr))
			return
		}
	}

	item, err := s.Lib.RefreshOne(req.Path)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("refresh %s failed: %v", req.Path, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": item})
}

type revertRequest struct {
	Paths []string `json:"paths"`
}

func (s *Server) handleRevert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req revertRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
		return
	}
	if len(req.Paths) == 0 {
		writeErr(w, http.StatusBadRequest, "paths must not be empty")
		return
	}

	updated := make([]PhotoItem, 0, len(req.Paths))
	for _, rel := range req.Paths {
		if err := s.Lib.Vault.Revert(rel); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		abs, _ := s.Lib.Vault.LibraryPath(rel)
		if abs != "" {
			if _, stErr := os.Stat(abs + ".xmp"); stErr == nil {
				meta, _ := exif.ParseFile(abs)
				orient := meta.Orientation
				if orient < 1 || orient > 8 {
					orient = 1
				}
				_ = xmp.UpdateFile(abs+".xmp", xmp.Patch{
					Orientation:        &orient,
					ResetDarktableFlip: true,
					ResetDarktableCrop: true,
				})
			}
		}
		item, err := s.Lib.RefreshOne(rel)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("refresh %s failed: %v", rel, err))
			return
		}
		updated = append(updated, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"updated": updated})
}

type trashRequest struct {
	Paths []string `json:"paths"`
}

func (s *Server) handleTrash(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		items := s.Lib.ListTrash()
		writeJSON(w, http.StatusOK, map[string]any{
			"trashRoot": s.Lib.TrashRoot,
			"count":     len(items),
			"photos":    items,
		})
		return
	}
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "GET or POST required")
		return
	}
	var req trashRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
		return
	}
	if len(req.Paths) == 0 {
		writeErr(w, http.StatusBadRequest, "paths must not be empty")
		return
	}
	for _, rel := range req.Paths {
		if err := s.Lib.Vault.Trash(rel); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	s.Lib.RemoveMany(req.Paths)
	writeJSON(w, http.StatusOK, map[string]any{
		"trashed":    req.Paths,
		"trashCount": s.Lib.TrashCount(),
	})
}

func (s *Server) handleUntrash(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req trashRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
		return
	}
	if len(req.Paths) == 0 {
		writeErr(w, http.StatusBadRequest, "paths must not be empty")
		return
	}

	restored := make([]PhotoItem, 0, len(req.Paths))
	for _, rel := range req.Paths {
		if err := s.Lib.Vault.Untrash(rel); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		item, err := s.Lib.RefreshOne(rel)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("refresh restored %s failed: %v", rel, err))
			return
		}
		restored = append(restored, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"restored":   restored,
		"trashCount": s.Lib.TrashCount(),
	})
}

type openExternalRequest struct {
	Path           string `json:"path"`
	App            string `json:"app"`            // "darktable" or "gimp"
	BackupOriginal bool   `json:"backupOriginal"` // stash untouched original before opening GIMP, etc.
}

func (s *Server) handleOpenExternal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req openExternalRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
		return
	}
	var bin string
	switch req.App {
	case "darktable":
		bin = "darktable"
	case "gimp":
		bin = "gimp"
	default:
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("unsupported external app %q (expected darktable or gimp)", req.App))
		return
	}

	abs, err := s.Lib.Vault.LibraryPath(req.Path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, stErr := os.Stat(abs); stErr != nil {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("photo not found: %s", req.Path))
		return
	}

	binPath, err := exec.LookPath(bin)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("%s is not installed in PATH", bin))
		return
	}

	var item *PhotoItem
	if req.BackupOriginal {
		if _, _, bErr := s.Lib.Vault.EnsureBackedUp(req.Path); bErr != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("backup original failed: %v", bErr))
			return
		}
		if refreshed, rErr := s.Lib.RefreshOne(req.Path); rErr == nil {
			item = &refreshed
		}
	}

	cmd := exec.Command(binPath, abs)
	if err := cmd.Start(); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("launch %s failed: %v", bin, err))
		return
	}
	go func() { _ = cmd.Wait() }()

	writeJSON(w, http.StatusOK, map[string]any{
		"launched": bin,
		"path":     abs,
		"item":     item,
	})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	s.onClientConnect()
	defer s.onClientDisconnect()

	_, _ = fmt.Fprintf(w, "data: {\"status\":\"connected\"}\n\n")
	flusher.Flush()

	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			_, _ = fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func (s *Server) onClientConnect() {
	s.clientMu.Lock()
	defer s.clientMu.Unlock()
	s.activeClients++
	s.everConnected = true
	if s.shutdownTimer != nil {
		s.shutdownTimer.Stop()
		s.shutdownTimer = nil
	}
}

func (s *Server) onClientDisconnect() {
	s.clientMu.Lock()
	defer s.clientMu.Unlock()
	if s.activeClients > 0 {
		s.activeClients--
	}
	if s.activeClients == 0 && s.everConnected && !s.Opts.Persist && !s.Opts.NoOpen {
		s.shutdownTimer = time.AfterFunc(3*time.Second, func() {
			s.clientMu.Lock()
			stillZero := s.activeClients == 0
			s.clientMu.Unlock()
			if stillZero && s.closed.CompareAndSwap(false, true) {
				close(s.closeCh)
			}
		})
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
