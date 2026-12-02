package xmp

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// Metadata represents darktable-compatible XMP fields to merge into a sidecar.
type Metadata struct {
	Tags        []string // hierarchical tags like "Album|Hawaii 2019", "People|Heidi"
	Description string
	Rating      int // 0 = unset, 1..5 = stars
	HasGPS      bool
	Lat         float64
	Lon         float64
}

// IsEmpty returns true if there is nothing to write.
func (m Metadata) IsEmpty() bool {
	return len(m.Tags) == 0 && m.Description == "" && m.Rating <= 0 && !m.HasGPS
}

// MergeFile reads an existing .xmp file (if any), merges m into it, and writes it back.
// Returns (changed, err).
func MergeFile(xmpPath string, m Metadata) (bool, error) {
	if m.IsEmpty() {
		return false, nil
	}

	var content string
	raw, err := os.ReadFile(xmpPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return false, err
		}
		content = newSkeleton()
	} else {
		content = string(raw)
	}

	updated, changed := MergeString(content, m)
	if !changed && err == nil {
		return false, nil
	}

	if mkErr := os.MkdirAll(filepath.Dir(xmpPath), 0o755); mkErr != nil {
		return false, mkErr
	}
	if wErr := os.WriteFile(xmpPath, []byte(updated), 0o644); wErr != nil {
		return false, wErr
	}
	return true, nil
}

// MergeString merges Metadata into an XMP XML string.
func MergeString(content string, m Metadata) (string, bool) {
	if m.IsEmpty() {
		return content, false
	}
	if !strings.Contains(content, "</rdf:Description>") {
		// Fallback: wrap a fresh skeleton if file is unrecognizable.
		content = newSkeleton()
	}

	orig := content
	content = ensureNamespaces(content)

	// Attributes on <rdf:Description ...>
	if m.Rating > 0 && !strings.Contains(content, "xmp:Rating=") && !strings.Contains(content, "<xmp:Rating>") {
		content = addDescAttr(content, fmt.Sprintf(`xmp:Rating="%d"`, m.Rating))
	}
	if m.HasGPS && !strings.Contains(content, "exif:GPSLatitude") {
		latStr := formatXMPCoord(m.Lat, 'N', 'S')
		lonStr := formatXMPCoord(m.Lon, 'E', 'W')
		content = addDescAttr(content, fmt.Sprintf(`exif:GPSLatitude="%s" exif:GPSLongitude="%s"`, latStr, lonStr))
	}

	// Description
	if m.Description != "" && !strings.Contains(content, "<dc:description>") {
		block := fmt.Sprintf("   <dc:description>\n    <rdf:Alt>\n     <rdf:li xml:lang=\"x-default\">%s</rdf:li>\n    </rdf:Alt>\n   </dc:description>\n", xmlEscape(m.Description))
		content = insertBeforeDescEnd(content, block)
	}

	// Tags: dc:subject (leaf names) and lr:hierarchicalSubject (full "A|B" paths)
	if len(m.Tags) > 0 {
		var leafTags []string
		var hierTags []string
		for _, t := range m.Tags {
			t = strings.TrimSpace(t)
			if t == "" {
				continue
			}
			hierTags = append(hierTags, t)
			parts := strings.Split(t, "|")
			leafTags = append(leafTags, parts[len(parts)-1])
		}
		content = mergeBagSection(content, "dc:subject", leafTags)
		content = mergeBagSection(content, "lr:hierarchicalSubject", hierTags)
	}

	return content, content != orig
}

func newSkeleton() string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<x:xmpmeta xmlns:x="adobe:ns:meta/" x:xmptk="photos-go">
 <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
  <rdf:Description rdf:about=""
    xmlns:exif="http://ns.adobe.com/exif/1.0/"
    xmlns:xmp="http://ns.adobe.com/xap/1.0/"
    xmlns:dc="http://purl.org/dc/elements/1.1/"
    xmlns:lr="http://ns.adobe.com/lightroom/1.0/">
  </rdf:Description>
 </rdf:RDF>
</x:xmpmeta>
`
}

func ensureNamespaces(content string) string {
	ns := map[string]string{
		"xmlns:exif=": `xmlns:exif="http://ns.adobe.com/exif/1.0/"`,
		"xmlns:xmp=":  `xmlns:xmp="http://ns.adobe.com/xap/1.0/"`,
		"xmlns:dc=":   `xmlns:dc="http://purl.org/dc/elements/1.1/"`,
		"xmlns:lr=":   `xmlns:lr="http://ns.adobe.com/lightroom/1.0/"`,
	}
	for k, decl := range ns {
		if !strings.Contains(content, k) {
			content = addDescAttr(content, decl)
		}
	}
	return content
}

func addDescAttr(content, attr string) string {
	idx := strings.Index(content, "<rdf:Description")
	if idx < 0 {
		return content
	}
	end := strings.Index(content[idx:], ">")
	if end < 0 {
		return content
	}
	pos := idx + end
	// Handle self-closing <rdf:Description ... /> if any
	if pos > 0 && content[pos-1] == '/' {
		pos--
	}
	return content[:pos] + "\n    " + attr + content[pos:]
}

func insertBeforeDescEnd(content, block string) string {
	idx := strings.LastIndex(content, "  </rdf:Description>")
	if idx < 0 {
		idx = strings.LastIndex(content, "</rdf:Description>")
	}
	if idx < 0 {
		return content
	}
	return content[:idx] + block + content[idx:]
}

func mergeBagSection(content, elemName string, items []string) string {
	openTag := "<" + elemName + ">"
	closeTag := "</" + elemName + ">"

	var toAdd []string
	for _, it := range items {
		li := "<rdf:li>" + xmlEscape(it) + "</rdf:li>"
		if !sectionContains(content, openTag, closeTag, li) {
			toAdd = append(toAdd, li)
		}
	}
	if len(toAdd) == 0 {
		return content
	}

	var lis strings.Builder
	for _, li := range toAdd {
		lis.WriteString("     ")
		lis.WriteString(li)
		lis.WriteByte('\n')
	}

	startIdx := strings.Index(content, openTag)
	if startIdx >= 0 {
		endIdx := strings.Index(content[startIdx:], closeTag)
		if endIdx >= 0 {
			section := content[startIdx : startIdx+endIdx]
			bagEnd := strings.Index(section, "</rdf:Bag>")
			if bagEnd >= 0 {
				insertAt := startIdx + bagEnd
				return content[:insertAt] + lis.String() + "    " + content[insertAt:]
			}
		}
	}

	block := fmt.Sprintf("   %s\n    <rdf:Bag>\n%s    </rdf:Bag>\n   %s\n", openTag, lis.String(), closeTag)
	return insertBeforeDescEnd(content, block)
}

func sectionContains(content, openTag, closeTag, needle string) bool {
	s := strings.Index(content, openTag)
	if s < 0 {
		return false
	}
	e := strings.Index(content[s:], closeTag)
	if e < 0 {
		return false
	}
	return strings.Contains(content[s:s+e], needle)
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func formatXMPCoord(deg float64, posDir, negDir byte) string {
	dir := posDir
	if deg < 0 {
		dir = negDir
		deg = -deg
	}
	d := int(math.Floor(deg))
	m := (deg - float64(d)) * 60.0
	return fmt.Sprintf("%d,%.4f%c", d, m, dir)
}
