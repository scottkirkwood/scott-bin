package triage

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"photos/internal/exif"
	"photos/internal/xmp"
)

// Options configures an Ollama photo triage run.
type Options struct {
	Root         string
	OutTSV       string
	OllamaURL    string
	Model        string
	Limit        int
	IncludeEdits bool
	DryRun       bool
	WriteXMP     bool
	AutoRotate   bool
}

// Result holds the classification for a single photo.
type Result struct {
	RelPath        string  `json:"rel_path"`
	Category       string  `json:"category"`        // photo | info | parking | junk
	Focus          string  `json:"focus"`           // sharp | soft | blurry
	RotationNeeded int     `json:"rotation_needed"` // 0 | 90 | 180 | 270
	Quality        int     `json:"quality"`         // 1..5
	SharpnessVar   float64 `json:"sharpness_var"`
	Reason         string  `json:"reason"`
	Tags           string  `json:"tags"`
}

// Stats summarizes a triage run.
type Stats struct {
	Processed   int
	SkippedDone int
	DeleteFlag  int
	InfoFlag    int
	ParkingFlag    int
	RotateFlag     int
	RotatedInPlace int
	Highlights     int
	Errors         int
}

var photoExts = map[string]bool{
	".jpg":  true,
	".jpeg": true,
	".png":  true,
	".gif":  true,
	".cr2":  true,
}

const systemPrompt = `You are a photo triage assistant. Analyze the image and return ONLY a JSON object with these exact keys:
- "category": one of "photo", "info", "screenshot", "parking", "junk"
  * "info": reference/record photos such as driver's license, IDs, bills, receipts, locker numbers, serial numbers, whiteboards, documents.
  * "screenshot": phone or computer screen captures (app UI, web pages, chat logs, maps screenshots, error dialogs).
  * "parking": photos of parking spots, parking garage level/aisle signs, or a car parked in a spot taken to remember where it is parked. Do NOT classify Tesla Superchargers or EV charging stations as "parking" (classify those as "photo").
  * "junk": accidental pocket/floor shots, lens cap, severe motion blur, completely out-of-focus, or unusable dark/blank frames.
  * "photo": all other normal photographs (people, travel, events, nature, pets, food, EV chargers, etc.).
- "focus": one of "sharp", "soft", "blurry".
- "rotation_needed": integer 0, 90, 180, or 270 (clockwise degrees needed to make the image upright; 0 if already upright).
- "quality": integer 1 to 5 (1=unusable/delete, 2=poor, 3=average, 4=good, 5=great).
- "reason": concise 8-20 word description of what is in the photo (mentioning key subjects, setting, and any visible text/names/signs) plus why it received this classification.`

// Run scans opts.Root, classifies photos with Ollama, appends to opts.OutTSV, and merges AI tags into .xmp sidecars.
func Run(opts Options) (Stats, error) {
	if opts.OllamaURL == "" {
		opts.OllamaURL = "http://localhost:11434"
	}
	if opts.Model == "" {
		opts.Model = "qwen2.5vl:7b"
	}

	doneMap, err := loadDoneMap(opts.OutTSV)
	if err != nil {
		return Stats{}, err
	}

	var paths []string
	err = filepath.WalkDir(opts.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := strings.ToLower(d.Name())
			if name == "videos" || (!opts.IncludeEdits && name == "edits") {
				return filepath.SkipDir
			}
			return nil
		}
		if photoExts[strings.ToLower(filepath.Ext(d.Name()))] {
			paths = append(paths, p)
		}
		return nil
	})
	if err != nil {
		return Stats{}, err
	}
	sort.Strings(paths)

	var stats Stats
	var outFile *os.File
	var w *bufio.Writer
	if !opts.DryRun {
		needHeader := false
		if _, err := os.Stat(opts.OutTSV); os.IsNotExist(err) {
			needHeader = true
		}
		outFile, err = os.OpenFile(opts.OutTSV, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return Stats{}, err
		}
		defer outFile.Close()
		w = bufio.NewWriter(outFile)
		if needHeader {
			fmt.Fprintln(w, "rel_path\tcategory\tfocus\trotation_needed\tquality\tsharpness_var\ttags\treason")
			_ = w.Flush()
		}
	}

	var todo []string
	for _, absPath := range paths {
		rel, err := filepath.Rel(opts.Root, absPath)
		if err != nil {
			rel = absPath
		}
		rel = filepath.ToSlash(rel)
		if doneMap[rel] {
			stats.SkippedDone++
			continue
		}
		todo = append(todo, absPath)
		if opts.Limit > 0 && len(todo) >= opts.Limit {
			break
		}
	}

	client := &http.Client{Timeout: 120 * time.Second}
	totalTodo := len(todo)
	startTime := time.Now()

	for _, absPath := range todo {
		rel, err := filepath.Rel(opts.Root, absPath)
		if err != nil {
			rel = absPath
		}
		rel = filepath.ToSlash(rel)

		b64, sharpVar, err := prepareThumbnail(absPath)
		if err != nil {
			stats.Errors++
			fmt.Fprintf(os.Stderr, "skip %s: %v\n", rel, err)
			continue
		}

		res, err := classifyWithOllama(client, opts.OllamaURL, opts.Model, b64)
		if err != nil {
			stats.Errors++
			fmt.Fprintf(os.Stderr, "ollama error on %s: %v\n", rel, err)
			continue
		}
		res.RelPath = rel
		res.SharpnessVar = sharpVar
		tags := TagsForResult(res)

		if opts.AutoRotate && !opts.DryRun && res.RotationNeeded != 0 {
			ext := strings.ToLower(filepath.Ext(absPath))
			if ext == ".jpg" || ext == ".jpeg" {
				if _, rErr := exif.RotateJPEGInPlace(absPath, res.RotationNeeded); rErr == nil {
					stats.RotatedInPlace++
					for i, t := range tags {
						if strings.HasPrefix(t, "AI|Rotate|") {
							tags[i] = fmt.Sprintf("AI|Rotated|%d", res.RotationNeeded)
						}
					}
				}
			}
		}

		res.Tags = strings.Join(tags, ",")

		stats.Processed++
		switch res.Category {
		case "info":
			stats.InfoFlag++
		case "parking":
			stats.ParkingFlag++
		}
		if res.RotationNeeded != 0 {
			stats.RotateFlag++
		}
		for _, t := range tags {
			if t == "AI|Action|Delete" {
				stats.DeleteFlag++
			}
			if t == "AI|Highlight" {
				stats.Highlights++
			}
		}

		pct := float64(stats.Processed) * 100.0 / float64(totalTodo)
		elapsed := time.Since(startTime)
		eta := time.Duration(0)
		if stats.Processed > 0 {
			perItem := elapsed / time.Duration(stats.Processed)
			eta = (perItem * time.Duration(totalTodo-stats.Processed)).Round(time.Second)
		}
		fmt.Printf("[%d/%d | %.1f%% | eta %s] %s -> cat=%s focus=%s rot=%d q=%d (%s)\n",
			stats.Processed, totalTodo, pct, eta, rel, res.Category, res.Focus, res.RotationNeeded, res.Quality, res.Reason)

		if !opts.DryRun {
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%.1f\t%s\t%s\n",
				sanitize(res.RelPath), res.Category, res.Focus, res.RotationNeeded,
				res.Quality, res.SharpnessVar, sanitize(res.Tags), sanitize(res.Reason))
			_ = w.Flush()

			if opts.WriteXMP {
				if _, err := xmp.MergeFile(absPath+".xmp", xmp.Metadata{Tags: tags}); err != nil {
					stats.Errors++
					fmt.Fprintf(os.Stderr, "xmp error on %s: %v\n", rel, err)
				}
			}
		}
	}

	return stats, nil
}

// TagsForResult maps a triage classification into hierarchical darktable AI tags.
func TagsForResult(r Result) []string {
	var tags []string
	switch r.Category {
	case "info":
		tags = append(tags, "AI|Category|Info")
	case "screenshot":
		tags = append(tags, "AI|Category|Screenshot")
	case "parking":
		tags = append(tags, "AI|Category|Parking", "AI|Action|Delete")
	case "junk":
		tags = append(tags, "AI|Action|Delete")
	}

	if r.Focus == "blurry" && r.Quality <= 2 && r.Category != "info" {
		tags = appendUnique(tags, "AI|Action|Delete")
	}

	switch r.Focus {
	case "sharp":
		tags = append(tags, "AI|Focus|Sharp")
	case "soft":
		tags = append(tags, "AI|Focus|Soft")
	case "blurry":
		tags = append(tags, "AI|Focus|Blurry")
	}

	if r.RotationNeeded == 90 || r.RotationNeeded == 180 || r.RotationNeeded == 270 {
		tags = append(tags, fmt.Sprintf("AI|Rotate|%d", r.RotationNeeded))
	}

	if r.Quality >= 1 && r.Quality <= 5 {
		tags = append(tags, fmt.Sprintf("AI|Quality|%d", r.Quality))
	}

	if r.Category == "photo" && r.Focus == "sharp" && r.Quality >= 4 {
		tags = append(tags, "AI|Highlight")
	}

	return tags
}

func appendUnique(slice []string, v string) []string {
	for _, s := range slice {
		if s == v {
			return slice
		}
	}
	return append(slice, v)
}

func loadDoneMap(tsvPath string) (map[string]bool, error) {
	done := make(map[string]bool)
	f, err := os.Open(tsvPath)
	if err != nil {
		if os.IsNotExist(err) {
			return done, nil
		}
		return nil, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "rel_path\t") {
			continue
		}
		if tab := strings.IndexByte(line, '\t'); tab > 0 {
			done[line[:tab]] = true
		}
	}
	return done, sc.Err()
}

func prepareThumbnail(path string) (string, float64, error) {
	meta, _ := exif.ParseFile(path)
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	var img image.Image
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".cr2" && meta.PreviewOffset > 0 && meta.PreviewLength > 0 {
		sr := io.NewSectionReader(f, meta.PreviewOffset, meta.PreviewLength)
		img, _, err = image.Decode(sr)
	}
	if img == nil {
		_, _ = f.Seek(0, io.SeekStart)
		img, _, err = image.Decode(f)
	}
	if err != nil {
		return "", 0, err
	}

	oriented := resizeAndOrient(img, meta.Orientation, 768)
	sharpVar := laplacianVariance(oriented)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, oriented, &jpeg.Options{Quality: 85}); err != nil {
		return "", 0, err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), sharpVar, nil
}

func resizeAndOrient(src image.Image, orientation, maxEdge int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	effW, effH := sw, sh
	if orientation >= 5 && orientation <= 8 {
		effW, effH = sh, sw
	}

	dw, dh := effW, effH
	if effW > maxEdge || effH > maxEdge {
		if effW >= effH {
			dw = maxEdge
			dh = (effH * maxEdge) / effW
		} else {
			dh = maxEdge
			dw = (effW * maxEdge) / effH
		}
	}
	if dw < 1 {
		dw = 1
	}
	if dh < 1 {
		dh = 1
	}

	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		fy := (float64(y) + 0.5) / float64(dh)
		for x := 0; x < dw; x++ {
			fx := (float64(x) + 0.5) / float64(dw)
			rx, ry := mapOrient(orientation, fx, fy)
			px := b.Min.X + int(rx*float64(sw))
			py := b.Min.Y + int(ry*float64(sh))
			if px >= b.Max.X {
				px = b.Max.X - 1
			}
			if py >= b.Max.Y {
				py = b.Max.Y - 1
			}
			dst.Set(x, y, src.At(px, py))
		}
	}
	return dst
}

func mapOrient(orientation int, fx, fy float64) (float64, float64) {
	switch orientation {
	case 2:
		return 1.0 - fx, fy
	case 3:
		return 1.0 - fx, 1.0 - fy
	case 4:
		return fx, 1.0 - fy
	case 5:
		return fy, fx
	case 6:
		return fy, 1.0 - fx
	case 7:
		return 1.0 - fy, 1.0 - fx
	case 8:
		return 1.0 - fy, fx
	default:
		return fx, fy
	}
}

func laplacianVariance(img *image.RGBA) float64 {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 3 || h < 3 {
		return 0
	}
	gray := make([]float64, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := img.RGBAAt(b.Min.X+x, b.Min.Y+y)
			gray[y*w+x] = 0.299*float64(c.R) + 0.587*float64(c.G) + 0.114*float64(c.B)
		}
	}
	var sum, sq float64
	n := float64((w - 2) * (h - 2))
	for y := 1; y < h-1; y++ {
		for x := 1; x < w-1; x++ {
			i := y*w + x
			lap := gray[i-w] + gray[i+w] + gray[i-1] + gray[i+1] - 4*gray[i]
			sum += lap
			sq += lap * lap
		}
	}
	mean := sum / n
	return sq/n - mean*mean
}

type chatReq struct {
	Model   string         `json:"model"`
	Stream  bool           `json:"stream"`
	Format  string         `json:"format"`
	Options map[string]any `json:"options"`
	Messages []chatMsg     `json:"messages"`
}

type chatMsg struct {
	Role    string   `json:"role"`
	Content string   `json:"content"`
	Images  []string `json:"images,omitempty"`
}

type chatResp struct {
	Message struct {
		Content string `json:"content"`
	} `json:"message"`
}

func classifyWithOllama(client *http.Client, baseURL, model, b64 string) (Result, error) {
	reqBody := chatReq{
		Model:  model,
		Stream: false,
		Format: "json",
		Options: map[string]any{
			"temperature": 0,
		},
		Messages: []chatMsg{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: "Classify this photo as JSON.", Images: []string{b64}},
		},
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return Result{}, err
	}

	resp, err := client.Post(strings.TrimRight(baseURL, "/")+"/api/chat", "application/json", bytes.NewReader(payload))
	if err != nil {
		return Result{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return Result{}, fmt.Errorf("ollama status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var cr chatResp
	if err := json.NewDecoder(resp.Body).Decode(&cr); err != nil {
		return Result{}, err
	}

	var res Result
	if err := json.Unmarshal([]byte(cr.Message.Content), &res); err != nil {
		return Result{}, fmt.Errorf("invalid model json %q: %w", cr.Message.Content, err)
	}
	res.Category = normalizeEnum(res.Category, []string{"photo", "info", "screenshot", "parking", "junk"}, "photo")
	res.Focus = normalizeEnum(res.Focus, []string{"sharp", "soft", "blurry"}, "sharp")
	if res.Quality < 1 || res.Quality > 5 {
		res.Quality = 3
	}
	if res.RotationNeeded != 90 && res.RotationNeeded != 180 && res.RotationNeeded != 270 {
		res.RotationNeeded = 0
	}
	return res, nil
}

func normalizeEnum(v string, allowed []string, fallback string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	for _, a := range allowed {
		if v == a {
			return a
		}
	}
	return fallback
}

func sanitize(s string) string {
	s = strings.ReplaceAll(s, "\t", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.TrimSpace(s)
}

// Keep unused color import referenced cleanly if needed, or remove.
var _ = color.RGBA{}
var _ = strconv.Itoa
