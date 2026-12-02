package main

import (
	"bufio"
	"fmt"
	"html"
	"io"
	"net/url"
	"strings"
)

// Attr represents an HTML attribute on a bookmark or folder tag.
type Attr struct {
	Key   string
	Value string
}

// Node represents either a bookmark folder or a bookmark link.
type Node struct {
	IsFolder bool
	Title    string
	URL      string
	Attrs    []Attr
	Children []*Node
}

// GetAttr returns the value of the named attribute (case-insensitive) and whether it was found.
func (n *Node) GetAttr(key string) (string, bool) {
	for _, a := range n.Attrs {
		if strings.EqualFold(a.Key, key) {
			return a.Value, true
		}
	}
	return "", false
}

// SetAttr sets or updates the named attribute (case-insensitive).
func (n *Node) SetAttr(key, value string) {
	for i := range n.Attrs {
		if strings.EqualFold(n.Attrs[i].Key, key) {
			n.Attrs[i].Value = value
			return
		}
	}
	n.Attrs = append(n.Attrs, Attr{Key: key, Value: value})
}

// BookmarkDoc represents a parsed Netscape bookmark file.
type BookmarkDoc struct {
	Title string
	Root  *Node
}

// ParseBookmarks parses a Netscape Bookmark HTML file from r.
func ParseBookmarks(r io.Reader) (*BookmarkDoc, error) {
	doc := &BookmarkDoc{
		Title: "Bookmarks",
		Root: &Node{
			IsFolder: true,
			Title:    "Root",
		},
	}

	stack := []*Node{doc.Root}
	var lastFolder *Node

	scanner := bufio.NewScanner(r)
	// Increase buffer size to handle long base64 ICON attributes.
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "<TITLE>") && strings.HasSuffix(upper, "</TITLE>"):
			doc.Title = html.UnescapeString(line[len("<TITLE>") : len(line)-len("</TITLE>")])
		case strings.HasPrefix(upper, "<DL>"):
			if lastFolder != nil {
				stack = append(stack, lastFolder)
				lastFolder = nil
			}
		case strings.HasPrefix(upper, "</DL>"):
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
			lastFolder = nil
		case strings.HasPrefix(upper, "<DT><H3"):
			node, err := parseTagLine(line, "<DT><H3", "</H3>", true)
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", lineNum, err)
			}
			parent := stack[len(stack)-1]
			parent.Children = append(parent.Children, node)
			lastFolder = node
		case strings.HasPrefix(upper, "<DT><A"):
			node, err := parseTagLine(line, "<DT><A", "</A>", false)
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", lineNum, err)
			}
			parent := stack[len(stack)-1]
			parent.Children = append(parent.Children, node)
			lastFolder = nil
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading bookmarks: %w", err)
	}

	return doc, nil
}

func parseTagLine(line, openPrefix, closeSuffix string, isFolder bool) (*Node, error) {
	if len(line) < len(openPrefix)+len(closeSuffix) {
		return nil, fmt.Errorf("malformed tag line: %q", line)
	}
	// Find the '>' that closes the opening tag, respecting quotes.
	inQuote := false
	gtIdx := -1
	for i := len(openPrefix); i < len(line); i++ {
		if line[i] == '"' {
			inQuote = !inQuote
		} else if line[i] == '>' && !inQuote {
			gtIdx = i
			break
		}
	}
	if gtIdx == -1 {
		return nil, fmt.Errorf("missing closing '>' in tag: %q", line)
	}

	attrStr := strings.TrimSpace(line[len(openPrefix):gtIdx])
	attrs, err := parseAttrs(attrStr)
	if err != nil {
		return nil, err
	}

	upper := strings.ToUpper(line)
	closeIdx := strings.LastIndex(upper, strings.ToUpper(closeSuffix))
	if closeIdx == -1 || closeIdx <= gtIdx {
		return nil, fmt.Errorf("missing closing %s in tag: %q", closeSuffix, line)
	}

	title := html.UnescapeString(line[gtIdx+1 : closeIdx])
	node := &Node{
		IsFolder: isFolder,
		Title:    title,
	}

	for _, a := range attrs {
		if !isFolder && strings.EqualFold(a.Key, "HREF") {
			node.URL = a.Value
		} else {
			node.Attrs = append(node.Attrs, a)
		}
	}
	return node, nil
}

func parseAttrs(s string) ([]Attr, error) {
	var attrs []Attr
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			break
		}
		eq := strings.IndexByte(s[i:], '=')
		if eq == -1 {
			return nil, fmt.Errorf("malformed attribute near %q", s[i:])
		}
		key := strings.TrimSpace(s[i : i+eq])
		i += eq + 1
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) || s[i] != '"' {
			return nil, fmt.Errorf("expected quoted value for attribute %q", key)
		}
		i++ // skip opening quote
		endQuote := strings.IndexByte(s[i:], '"')
		if endQuote == -1 {
			return nil, fmt.Errorf("unterminated quote for attribute %q", key)
		}
		val := html.UnescapeString(s[i : i+endQuote])
		i += endQuote + 1
		attrs = append(attrs, Attr{Key: key, Value: val})
	}
	return attrs, nil
}

// WriteHTML writes the BookmarkDoc in Netscape Bookmark HTML format.
func (d *BookmarkDoc) WriteHTML(w io.Writer) error {
	bw := bufio.NewWriter(w)
	header := fmt.Sprintf(`<!DOCTYPE NETSCAPE-Bookmark-file-1>
<!-- This is an automatically generated file.
     It will be read and overwritten.
     DO NOT EDIT! -->
<META HTTP-EQUIV="Content-Type" CONTENT="text/html; charset=UTF-8">
<TITLE>%s</TITLE>
<H1>%s</H1>
`, html.EscapeString(d.Title), html.EscapeString(d.Title))

	if _, err := bw.WriteString(header); err != nil {
		return err
	}
	if err := writeFolderChildren(bw, d.Root, 0); err != nil {
		return err
	}
	return bw.Flush()
}

func writeFolderChildren(bw *bufio.Writer, folder *Node, depth int) error {
	indent := strings.Repeat("    ", depth)
	if _, err := bw.WriteString(indent + "<DL><p>\n"); err != nil {
		return err
	}
	childIndent := strings.Repeat("    ", depth+1)
	for _, child := range folder.Children {
		if child.IsFolder {
			if _, err := fmt.Fprintf(bw, "%s<DT><H3%s>%s</H3>\n", childIndent, formatAttrs(child.Attrs), html.EscapeString(child.Title)); err != nil {
				return err
			}
			if err := writeFolderChildren(bw, child, depth+1); err != nil {
				return err
			}
		} else {
			attrs := append([]Attr{{Key: "HREF", Value: child.URL}}, child.Attrs...)
			if _, err := fmt.Fprintf(bw, "%s<DT><A%s>%s</A>\n", childIndent, formatAttrs(attrs), html.EscapeString(child.Title)); err != nil {
				return err
			}
		}
	}
	if _, err := bw.WriteString(indent + "</DL><p>\n"); err != nil {
		return err
	}
	return nil
}

func formatAttrs(attrs []Attr) string {
	if len(attrs) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, a := range attrs {
		sb.WriteByte(' ')
		sb.WriteString(a.Key)
		sb.WriteString(`="`)
		sb.WriteString(html.EscapeString(a.Value))
		sb.WriteByte('"')
	}
	return sb.String()
}

// Walk traverses the bookmark tree depth-first, passing each node and its folder path.
func (d *BookmarkDoc) Walk(fn func(path []string, node *Node)) {
	walkNode(nil, d.Root, fn)
}

func walkNode(path []string, folder *Node, fn func(path []string, node *Node)) {
	for _, child := range folder.Children {
		fn(path, child)
		if child.IsFolder {
			nextPath := make([]string, len(path)+1)
			copy(nextPath, path)
			nextPath[len(path)] = child.Title
			walkNode(nextPath, child, fn)
		}
	}
}

// Stats returns the total number of folders and bookmarks in the document.
func (d *BookmarkDoc) Stats() (folders, bookmarks int) {
	d.Walk(func(_ []string, n *Node) {
		if n.IsFolder {
			folders++
		} else {
			bookmarks++
		}
	})
	return folders, bookmarks
}

// NormalizeURL normalizes a URL for duplicate detection (lowercases scheme/host, trims trailing slash on path).
func NormalizeURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return strings.TrimSpace(raw)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	if u.Path == "/" {
		u.Path = ""
	} else {
		u.Path = strings.TrimRight(u.Path, "/")
	}
	return u.String()
}
