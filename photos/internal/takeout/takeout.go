package takeout

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Meta holds parsed Google Takeout sidecar and folder metadata.
type Meta struct {
	TakenTime   time.Time
	Description string
	Favorited   bool
	Archived    bool
	HasGPS      bool
	Lat         float64
	Lon         float64
	People      []string
	Album       string
}

type rawJSON struct {
	Title          string `json:"title"`
	Description    string `json:"description"`
	Favorited      bool   `json:"favorited"`
	Archived       bool   `json:"archived"`
	PhotoTakenTime struct {
		Timestamp string `json:"timestamp"`
	} `json:"photoTakenTime"`
	GeoData struct {
		Latitude  float64 `json:"latitude"`
		Longitude float64 `json:"longitude"`
	} `json:"geoData"`
	GeoDataExif struct {
		Latitude  float64 `json:"latitude"`
		Longitude float64 `json:"longitude"`
	} `json:"geoDataExif"`
	People []struct {
		Name string `json:"name"`
	} `json:"people"`
}

// FindSidecar looks for a Google Takeout JSON sidecar next to mediaPath and extracts metadata.
func FindSidecar(mediaPath string) (Meta, bool) {
	jsonPath := findJSONPath(mediaPath)
	album := albumFromPath(mediaPath)
	if jsonPath == "" {
		if album != "" {
			return Meta{Album: album}, true
		}
		return Meta{}, false
	}

	data, err := os.ReadFile(jsonPath)
	if err != nil {
		if album != "" {
			return Meta{Album: album}, true
		}
		return Meta{}, false
	}

	var r rawJSON
	if err := json.Unmarshal(data, &r); err != nil {
		return Meta{}, false
	}

	m := Meta{
		Description: strings.TrimSpace(r.Description),
		Favorited:   r.Favorited,
		Archived:    r.Archived,
		Album:       album,
	}

	if r.PhotoTakenTime.Timestamp != "" {
		if sec, err := strconv.ParseInt(r.PhotoTakenTime.Timestamp, 10, 64); err == nil && sec > 0 {
			m.TakenTime = time.Unix(sec, 0).UTC()
		}
	}

	lat, lon := r.GeoData.Latitude, r.GeoData.Longitude
	if lat == 0 && lon == 0 {
		lat, lon = r.GeoDataExif.Latitude, r.GeoDataExif.Longitude
	}
	if lat != 0 || lon != 0 {
		m.HasGPS = true
		m.Lat = lat
		m.Lon = lon
	}

	for _, p := range r.People {
		name := strings.TrimSpace(p.Name)
		if name != "" {
			m.People = append(m.People, name)
		}
	}

	return m, true
}

func findJSONPath(mediaPath string) string {
	candidates := []string{
		mediaPath + ".supplemental-metadata.json",
		mediaPath + ".json",
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}

	// Handle Google Takeout's truncated supplemental-metadata suffix on long filenames.
	dir := filepath.Dir(mediaPath)
	base := filepath.Base(mediaPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	prefix := base + ".supplemental-"
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, ".json") && strings.HasPrefix(name, prefix) {
			return filepath.Join(dir, name)
		}
	}
	return ""
}

func albumFromPath(mediaPath string) string {
	slash := filepath.ToSlash(mediaPath)
	idx := strings.Index(slash, "/Google Photos/")
	if idx < 0 {
		return ""
	}
	rest := slash[idx+len("/Google Photos/"):]
	parts := strings.Split(rest, "/")
	if len(parts) < 2 {
		return ""
	}
	folder := strings.TrimSpace(parts[0])
	low := strings.ToLower(folder)
	if folder == "" || strings.HasPrefix(low, "photos from ") || low == "trash" || low == "bin" {
		return ""
	}
	return folder
}

// Tags converts Takeout metadata into hierarchical darktable tags.
func (m Meta) Tags() []string {
	var tags []string
	if m.Album != "" {
		if strings.EqualFold(m.Album, "Archive") {
			tags = append(tags, "GooglePhotos|Archived")
		} else {
			tags = append(tags, "Album|"+m.Album)
		}
	}
	if m.Archived && !strings.EqualFold(m.Album, "Archive") {
		tags = append(tags, "GooglePhotos|Archived")
	}
	for _, p := range m.People {
		tags = append(tags, "People|"+p)
	}
	return tags
}
