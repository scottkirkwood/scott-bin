package xmp

import (
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Doc represents the parsed metadata from a darktable/Lightroom XMP sidecar.
type Doc struct {
	Rating           int      // -1 = rejected, 0 = unrated, 1..5 = stars
	HasRating        bool     // true if an explicit user rating was present
	Description      string   // <dc:description> default alt text
	Tags             []string // unified user/AI tags (hierarchical preferred over redundant leaf tags)
	HierarchicalTags []string // raw <lr:hierarchicalSubject> entries
	SubjectTags      []string // raw <dc:subject> entries
	DateTimeOriginal string   // exif:DateTimeOriginal if present in XMP
	Orientation      int      // tiff:Orientation if present in XMP
	HasGPS           bool     // true if exif:GPSLatitude & exif:GPSLongitude are present
	Lat              float64  // decimal latitude
	Lon              float64  // decimal longitude
}

// Patch describes an update to apply to an XMP sidecar while preserving darktable fields.
type Patch struct {
	Rating               *int      // nil = unchanged; 0 = unrated (removes xmp:Rating or sets 0); -1..5 = set
	Description          *string   // nil = unchanged; "" = remove description; non-empty = set
	SetTags              *[]string // nil = unchanged; replaces all non-internal tags
	AddTags              []string  // tags to add
	RemoveTags           []string  // tags to remove (matches full hierarchical tag or leaf)
	Orientation          *int      // nil = unchanged; 1..8 = set tiff:Orientation
	ResetDarktableFlip   bool      // if true, removes stale darktable "flip" history entries so darktable doesn't double-rotate
	ResetDarktableCrop   bool      // if true, removes stale darktable "crop"/"clipping" history entries after physical crop
}

var (
	reAttrRating      = regexp.MustCompile(`\bxmp:Rating="(-?\d+)"`)
	reElemRating      = regexp.MustCompile(`<xmp:Rating>\s*(-?\d+)\s*</xmp:Rating>`)
	reAttrUserRated   = regexp.MustCompile(`[ \t\n]*\bphotos:UserRated="[^"]*"`)
	reAttrOrient      = regexp.MustCompile(`\btiff:Orientation="(\d+)"`)
	reElemOrient      = regexp.MustCompile(`<tiff:Orientation>\s*(\d+)\s*</tiff:Orientation>`)
	reAttrDTO         = regexp.MustCompile(`\bexif:DateTimeOriginal="([^"]+)"`)
	reAttrGPSLat      = regexp.MustCompile(`\bexif:GPSLatitude="([^"]+)"`)
	reAttrGPSLon      = regexp.MustCompile(`\bexif:GPSLongitude="([^"]+)"`)
	reDescBlock       = regexp.MustCompile(`(?s)[ \t]*<dc:description>.*?</dc:description>\n?`)
	reDescLi          = regexp.MustCompile(`(?s)<dc:description>.*?<rdf:li[^>]*>(.*?)</rdf:li>.*?</dc:description>`)
	reSubjectBlock    = regexp.MustCompile(`(?s)[ \t]*<dc:subject>.*?</dc:subject>\n?`)
	reHierBlock       = regexp.MustCompile(`(?s)[ \t]*<lr:hierarchicalSubject>.*?</lr:hierarchicalSubject>\n?`)
	reBagLi           = regexp.MustCompile(`(?s)<rdf:li[^>]*>(.*?)</rdf:li>`)
	reDarktableHistLi = regexp.MustCompile(`(?s)[ \t]*<rdf:li\b[^>]*darktable:operation="([^"]+)"[^>]*?(?:/>|>.*?</rdf:li>)\n?`)
	reAttrHistoryEnd  = regexp.MustCompile(`\bdarktable:history_end="(\d+)"`)
)

// ReadFile parses an XMP sidecar file. If the file does not exist, an empty Doc is returned without error.
func ReadFile(xmpPath string) (Doc, error) {
	raw, err := os.ReadFile(xmpPath)
	if err != nil {
		if os.IsNotExist(err) {
			return Doc{}, nil
		}
		return Doc{}, err
	}
	return ParseString(string(raw)), nil
}

// ParseString extracts rating, description, tags, date, and orientation from an XMP XML string.
func ParseString(content string) Doc {
	var d Doc

	if m := reAttrRating.FindStringSubmatch(content); m != nil {
		if v, err := strconv.Atoi(m[1]); err == nil {
			d.Rating = v
			d.HasRating = v != 0
		}
	} else if m := reElemRating.FindStringSubmatch(content); m != nil {
		if v, err := strconv.Atoi(m[1]); err == nil {
			d.Rating = v
			d.HasRating = v != 0
		}
	}

	// Darktable's factory default ui_last/import_initial_rating=1 stamps xmp:Rating="1" onto every
	// imported photo even when never rated by the user. Treat Darktable-imported Rating=1 as unstarred (0)
	// unless explicitly user-rated via photos:UserRated="1".
	if d.Rating == 1 && strings.Contains(content, "darktable:import_timestamp=") && !strings.Contains(content, `photos:UserRated="1"`) {
		d.Rating = 0
		d.HasRating = false
	}

	if mLat := reAttrGPSLat.FindStringSubmatch(content); mLat != nil {
		if mLon := reAttrGPSLon.FindStringSubmatch(content); mLon != nil {
			lat, ok1 := parseXMPCoord(mLat[1])
			lon, ok2 := parseXMPCoord(mLon[1])
			if ok1 && ok2 && (lat != 0 || lon != 0) {
				d.HasGPS = true
				d.Lat = lat
				d.Lon = lon
			}
		}
	}

	if m := reAttrOrient.FindStringSubmatch(content); m != nil {
		d.Orientation, _ = strconv.Atoi(m[1])
	} else if m := reElemOrient.FindStringSubmatch(content); m != nil {
		d.Orientation, _ = strconv.Atoi(m[1])
	}

	if m := reAttrDTO.FindStringSubmatch(content); m != nil {
		d.DateTimeOriginal = xmlUnescape(strings.TrimSpace(m[1]))
	}

	if m := reDescLi.FindStringSubmatch(content); m != nil {
		d.Description = xmlUnescape(strings.TrimSpace(m[1]))
	}

	if m := reHierBlock.FindString(content); m != "" {
		d.HierarchicalTags = extractLiValues(m)
	}
	if m := reSubjectBlock.FindString(content); m != "" {
		d.SubjectTags = extractLiValues(m)
	}

	d.Tags = unifyTags(d.HierarchicalTags, d.SubjectTags)
	return d
}

func extractLiValues(section string) []string {
	matches := reBagLi.FindAllStringSubmatch(section, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]string, 0, len(matches))
	seen := make(map[string]bool, len(matches))
	for _, m := range matches {
		val := strings.TrimSpace(xmlUnescape(m[1]))
		if val == "" || seen[val] {
			continue
		}
		seen[val] = true
		out = append(out, val)
	}
	return out
}

func isInternalDarktableTag(t string) bool {
	return strings.HasPrefix(t, "darktable|")
}

// unifyTags merges hierarchical tags with any standalone flat dc:subject tags,
// omitting internal darktable|* tags and flat leaf segments already covered by hierarchical tags.
func unifyTags(hier, flat []string) []string {
	covered := make(map[string]bool)
	var out []string
	seen := make(map[string]bool)

	for _, h := range hier {
		for _, part := range strings.Split(h, "|") {
			covered[strings.TrimSpace(part)] = true
		}
		if isInternalDarktableTag(h) {
			continue
		}
		if !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}

	for _, f := range flat {
		if covered[f] || isInternalDarktableTag(f) {
			continue
		}
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

// UpdateFile applies patch to xmpPath (creating the sidecar if needed) atomically.
func UpdateFile(xmpPath string, patch Patch) error {
	var content string
	raw, err := os.ReadFile(xmpPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		content = newSkeleton()
	} else {
		content = string(raw)
	}

	updated := UpdateString(content, patch)
	if err == nil && updated == content {
		return nil
	}

	dir := filepath.Dir(xmpPath)
	if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
		return mkErr
	}
	tmp := xmpPath + ".tmp"
	if wErr := os.WriteFile(tmp, []byte(updated), 0o644); wErr != nil {
		return wErr
	}
	return os.Rename(tmp, xmpPath)
}

// UpdateString applies patch to an XMP XML string while keeping darktable metadata intact.
func UpdateString(content string, patch Patch) string {
	if !strings.Contains(content, "</rdf:Description>") {
		content = newSkeleton()
	}
	content = ensureNamespaces(content)
	if patch.Orientation != nil && !strings.Contains(content, "xmlns:tiff=") {
		content = addDescAttr(content, `xmlns:tiff="http://ns.adobe.com/tiff/1.0/"`)
	}

	// 1. Rating
	if patch.Rating != nil {
		r := *patch.Rating
		content = reElemRating.ReplaceAllString(content, "")
		content = reAttrUserRated.ReplaceAllString(content, "")
		if r >= 1 && !strings.Contains(content, "xmlns:photos=") {
			content = addDescAttr(content, `xmlns:photos="http://forusers.com/photos/1.0/"`)
		}
		if reAttrRating.MatchString(content) {
			content = reAttrRating.ReplaceAllString(content, fmt.Sprintf(`xmp:Rating="%d"`, r))
		} else {
			content = addDescAttr(content, fmt.Sprintf(`xmp:Rating="%d"`, r))
		}
		if r >= 1 {
			content = addDescAttr(content, `photos:UserRated="1"`)
		}
	}

	// 2. Orientation
	if patch.Orientation != nil {
		o := *patch.Orientation
		content = reElemOrient.ReplaceAllString(content, "")
		if reAttrOrient.MatchString(content) {
			content = reAttrOrient.ReplaceAllString(content, fmt.Sprintf(`tiff:Orientation="%d"`, o))
		} else {
			content = addDescAttr(content, fmt.Sprintf(`tiff:Orientation="%d"`, o))
		}
	}

	// 3. Description
	if patch.Description != nil {
		desc := strings.TrimSpace(*patch.Description)
		content = reDescBlock.ReplaceAllString(content, "")
		if desc != "" {
			block := fmt.Sprintf("   <dc:description>\n    <rdf:Alt>\n     <rdf:li xml:lang=\"x-default\">%s</rdf:li>\n    </rdf:Alt>\n   </dc:description>\n", xmlEscape(desc))
			content = insertBeforeDescEnd(content, block)
		}
	}

	// 4. Tags
	if patch.SetTags != nil || len(patch.AddTags) > 0 || len(patch.RemoveTags) > 0 {
		existing := ParseString(content)
		// Preserve internal darktable|* hierarchical tags if any existed.
		var internalHier []string
		for _, h := range existing.HierarchicalTags {
			if isInternalDarktableTag(h) {
				internalHier = append(internalHier, h)
			}
		}

		var working []string
		if patch.SetTags != nil {
			working = append(working, (*patch.SetTags)...)
		} else {
			working = append(working, existing.Tags...)
		}

		if len(patch.RemoveTags) > 0 {
			rem := make(map[string]bool, len(patch.RemoveTags))
			for _, t := range patch.RemoveTags {
				t = strings.TrimSpace(t)
				if t != "" {
					rem[t] = true
				}
			}
			filtered := working[:0]
			for _, t := range working {
				leaf := t
				if idx := strings.LastIndex(t, "|"); idx >= 0 {
					leaf = t[idx+1:]
				}
				if rem[t] || rem[leaf] {
					continue
				}
				filtered = append(filtered, t)
			}
			working = filtered
		}

		working = append(working, patch.AddTags...)

		// Deduplicate and clean tags.
		var finalHier []string
		seenHier := make(map[string]bool)
		for _, h := range internalHier {
			if !seenHier[h] {
				seenHier[h] = true
				finalHier = append(finalHier, h)
			}
		}
		for _, t := range working {
			t = cleanTag(t)
			if t == "" || seenHier[t] {
				continue
			}
			seenHier[t] = true
			finalHier = append(finalHier, t)
		}

		// Build dc:subject from leaf/component tags (preserving darktable's convention for darktable|format|jpg
		// and leaf names for user hierarchical tags).
		var finalSubject []string
		seenSubj := make(map[string]bool)
		addSubj := func(s string) {
			s = strings.TrimSpace(s)
			if s != "" && !seenSubj[s] {
				seenSubj[s] = true
				finalSubject = append(finalSubject, s)
			}
		}
		for _, h := range finalHier {
			if isInternalDarktableTag(h) {
				for _, p := range strings.Split(h, "|") {
					addSubj(p)
				}
			} else {
				parts := strings.Split(h, "|")
				addSubj(parts[len(parts)-1])
			}
		}

		content = reSubjectBlock.ReplaceAllString(content, "")
		content = reHierBlock.ReplaceAllString(content, "")
		if len(finalSubject) > 0 {
			content = insertBeforeDescEnd(content, buildBagBlock("dc:subject", finalSubject))
		}
		if len(finalHier) > 0 {
			content = insertBeforeDescEnd(content, buildBagBlock("lr:hierarchicalSubject", finalHier))
		}
	}

	// 5. Reset darktable geometry history entries if image pixels/EXIF orientation changed externally.
	if patch.ResetDarktableFlip || patch.ResetDarktableCrop {
		content = stripDarktableOps(content, patch.ResetDarktableFlip, patch.ResetDarktableCrop)
	}

	return content
}

func cleanTag(t string) string {
	parts := strings.Split(t, "|")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "|")
}

func buildBagBlock(elemName string, items []string) string {
	var sb strings.Builder
	sb.WriteString("   <")
	sb.WriteString(elemName)
	sb.WriteString(">\n    <rdf:Bag>\n")
	for _, it := range items {
		sb.WriteString("     <rdf:li>")
		sb.WriteString(xmlEscape(it))
		sb.WriteString("</rdf:li>\n")
	}
	sb.WriteString("    </rdf:Bag>\n   </")
	sb.WriteString(elemName)
	sb.WriteString(">\n")
	return sb.String()
}

func stripDarktableOps(content string, dropFlip, dropCrop bool) string {
	hStart := strings.Index(content, "<darktable:history>")
	if hStart < 0 {
		return content
	}
	hEndRel := strings.Index(content[hStart:], "</darktable:history>")
	if hEndRel < 0 {
		return content
	}
	hEnd := hStart + hEndRel + len("</darktable:history>")
	section := content[hStart:hEnd]

	removed := 0
	kept := 0
	newSection := reDarktableHistLi.ReplaceAllStringFunc(section, func(li string) string {
		m := reDarktableHistLi.FindStringSubmatch(li)
		if m == nil {
			kept++
			return li
		}
		op := m[1]
		if (dropFlip && op == "flip") || (dropCrop && (op == "crop" || op == "clipping" || op == "ashift")) {
			removed++
			return ""
		}
		kept++
		return li
	})
	if removed == 0 {
		return content
	}
	updated := content[:hStart] + newSection + content[hEnd:]
	if reAttrHistoryEnd.MatchString(updated) {
		updated = reAttrHistoryEnd.ReplaceAllString(updated, fmt.Sprintf(`darktable:history_end="%d"`, kept))
	}
	return updated
}

func xmlUnescape(s string) string {
	if !strings.ContainsRune(s, '&') {
		return s
	}
	type wrapper struct {
		Val string `xml:",chardata"`
	}
	var w wrapper
	if err := xml.Unmarshal([]byte("<w>"+s+"</w>"), &w); err == nil {
		return w.Val
	}
	r := strings.NewReplacer(
		"&amp;", "&",
		"&lt;", "<",
		"&gt;", ">",
		"&quot;", `"`,
		"&apos;", "'",
	)
	return r.Replace(s)
}

// SortedUniqueTags returns sorted unique tags across multiple tag slices.
func SortedUniqueTags(lists ...[]string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, l := range lists {
		for _, t := range l {
			t = cleanTag(t)
			if t != "" && !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
	}
	sort.Strings(out)
	return out
}

// parseXMPCoord parses XMP GPS strings like "43,27.7620N", "80,35.5020W", "43,27,45.7N", or "-80.5917".
func parseXMPCoord(raw string) (float64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	neg := false
	last := s[len(s)-1]
	switch last {
	case 'N', 'n', 'E', 'e':
		s = s[:len(s)-1]
	case 'S', 's', 'W', 'w':
		neg = true
		s = s[:len(s)-1]
	}
	parts := strings.Split(s, ",")
	var val float64
	switch len(parts) {
	case 1:
		v, err := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		if err != nil {
			return 0, false
		}
		val = v
	case 2:
		d, err1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		m, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if err1 != nil || err2 != nil {
			return 0, false
		}
		val = d + m/60.0
	case 3:
		d, err1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		m, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		sec, err3 := strconv.ParseFloat(strings.TrimSpace(parts[2]), 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return 0, false
		}
		val = d + m/60.0 + sec/3600.0
	default:
		return 0, false
	}
	if neg && val > 0 {
		val = -val
	}
	return val, true
}
