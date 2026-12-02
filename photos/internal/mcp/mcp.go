package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"photos/internal/organize"
)

// PhotoRecord combines catalog.tsv and triage.tsv metadata for fast search.
type PhotoRecord struct {
	RelPath      string `json:"rel_path"`
	AbsPath      string `json:"abs_path"`
	Role         string `json:"role"`
	BestDate     string `json:"best_date,omitempty"`
	Camera       string `json:"camera,omitempty"`
	Width        int    `json:"width,omitempty"`
	Height       int    `json:"height,omitempty"`
	Category     string `json:"category,omitempty"`
	Focus        string `json:"focus,omitempty"`
	Rotation     int    `json:"rotation_needed,omitempty"`
	Quality      int    `json:"quality,omitempty"`
	Tags         string `json:"tags,omitempty"`
	Description  string `json:"description,omitempty"`
	searchBlob   string
}

type index struct {
	root        string
	records     []PhotoRecord
	catModTime  time.Time
	triModTime  time.Time
}

func newIndex(root string) *index {
	return &index{root: root}
}

func (idx *index) ensureFresh() error {
	catPath := filepath.Join(idx.root, "catalog.tsv")
	triPath := filepath.Join(idx.root, "triage.tsv")

	var catMod, triMod time.Time
	if st, err := os.Stat(catPath); err == nil {
		catMod = st.ModTime()
	}
	if st, err := os.Stat(triPath); err == nil {
		triMod = st.ModTime()
	}

	if len(idx.records) > 0 && catMod.Equal(idx.catModTime) && triMod.Equal(idx.triModTime) {
		return nil
	}

	byRel := make(map[string]*PhotoRecord)
	if rows, err := organize.ReadCatalogTSV(catPath); err == nil {
		for _, r := range rows {
			rec := &PhotoRecord{
				RelPath:  r.RelPath,
				AbsPath:  filepath.Join(idx.root, filepath.FromSlash(r.RelPath)),
				Role:     r.Role,
				BestDate: r.BestDate,
				Camera:   r.Camera,
				Width:    r.Width,
				Height:   r.Height,
			}
			byRel[r.RelPath] = rec
		}
	}

	if f, err := os.Open(triPath); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if line == "" || strings.HasPrefix(line, "rel_path\t") {
				continue
			}
			cols := strings.Split(line, "\t")
			if len(cols) < 8 {
				continue
			}
			rel := cols[0]
			rec, ok := byRel[rel]
			if !ok {
				rec = &PhotoRecord{
					RelPath: rel,
					AbsPath: filepath.Join(idx.root, filepath.FromSlash(rel)),
				}
				byRel[rel] = rec
			}
			rec.Category = cols[1]
			rec.Focus = cols[2]
			rec.Rotation, _ = strconv.Atoi(cols[3])
			rec.Quality, _ = strconv.Atoi(cols[4])
			rec.Tags = cols[6]
			rec.Description = cols[7]
		}
		f.Close()
	}

	records := make([]PhotoRecord, 0, len(byRel))
	for _, rec := range byRel {
		mergeXMPIntoRecord(rec)
		rec.searchBlob = strings.ToLower(strings.Join([]string{
			rec.RelPath, rec.Camera, rec.BestDate, rec.Category,
			rec.Focus, rec.Tags, rec.Description,
		}, " "))
		records = append(records, *rec)
	}
	sort.Slice(records, func(i, j int) bool {
		return records[i].RelPath < records[j].RelPath
	})

	idx.records = records
	idx.catModTime = catMod
	idx.triModTime = triMod
	return nil
}

var (
	reXMPLi   = regexp.MustCompile(`<rdf:li[^>]*>([^<]+)</rdf:li>`)
	reXMPDesc = regexp.MustCompile(`(?s)<dc:description>.*?<rdf:li[^>]*>([^<]+)</rdf:li>.*?</dc:description>`)
)

func mergeXMPIntoRecord(rec *PhotoRecord) {
	data, err := os.ReadFile(rec.AbsPath + ".xmp")
	if err != nil {
		return
	}
	s := string(data)
	var extraTags []string
	seen := make(map[string]bool)
	for _, existing := range strings.Split(rec.Tags, ",") {
		existing = strings.TrimSpace(existing)
		if existing != "" {
			seen[existing] = true
		}
	}
	for _, m := range reXMPLi.FindAllStringSubmatch(s, -1) {
		val := strings.TrimSpace(m[1])
		if val == "" || seen[val] {
			continue
		}
		seen[val] = true
		extraTags = append(extraTags, val)
	}
	if len(extraTags) > 0 {
		if rec.Tags != "" {
			rec.Tags += "," + strings.Join(extraTags, ",")
		} else {
			rec.Tags = strings.Join(extraTags, ",")
		}
	}
	if rec.Description == "" {
		if m := reXMPDesc.FindStringSubmatch(s); m != nil {
			rec.Description = strings.TrimSpace(m[1])
		}
	}
}

// SearchParams defines filters for search_photos.
type SearchParams struct {
	Query      string `json:"query"`
	Category   string `json:"category"`
	Focus      string `json:"focus"`
	MinQuality int    `json:"min_quality"`
	Year       string `json:"year"`
	Limit      int    `json:"limit"`
}

func (idx *index) search(p SearchParams) ([]PhotoRecord, error) {
	if err := idx.ensureFresh(); err != nil {
		return nil, err
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 25
	}
	if limit > 100 {
		limit = 100
	}

	terms := strings.Fields(strings.ToLower(p.Query))
	cat := strings.ToLower(strings.TrimSpace(p.Category))
	foc := strings.ToLower(strings.TrimSpace(p.Focus))
	yr := strings.TrimSpace(p.Year)

	var out []PhotoRecord
	for _, r := range idx.records {
		if cat != "" && strings.ToLower(r.Category) != cat {
			continue
		}
		if foc != "" && strings.ToLower(r.Focus) != foc {
			continue
		}
		if p.MinQuality > 0 && r.Quality < p.MinQuality {
			continue
		}
		if yr != "" && !strings.HasPrefix(r.BestDate, yr) && !strings.HasPrefix(r.RelPath, yr+"/") {
			continue
		}
		match := true
		for _, t := range terms {
			if !strings.Contains(r.searchBlob, t) {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		out = append(out, r)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (idx *index) stats() (map[string]any, error) {
	if err := idx.ensureFresh(); err != nil {
		return nil, err
	}
	byCat := make(map[string]int)
	triaged := 0
	highlights := 0
	for _, r := range idx.records {
		if r.Category != "" {
			triaged++
			byCat[r.Category]++
		}
		if strings.Contains(r.Tags, "AI|Highlight") {
			highlights++
		}
	}
	return map[string]any{
		"total_records": len(idx.records),
		"triaged":       triaged,
		"highlights":    highlights,
		"by_category":   byCat,
	}, nil
}

// JSON-RPC 2.0 wire types.
type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcErr         `json:"error,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// ServeStdio runs the MCP JSON-RPC server over r and w.
func ServeStdio(root string, r io.Reader, w io.Writer) error {
	idx := newIndex(root)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(w)

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req rpcReq
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(rpcResp{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcErr{Code: -32700, Message: err.Error()}})
			continue
		}
		// Notifications have no ID.
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue
		}

		resp := handleRequest(idx, req)
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return sc.Err()
}

func handleRequest(idx *index, req rpcReq) rpcResp {
	switch req.Method {
	case "initialize":
		return rpcResp{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "photos-mcp",
					"version": "1.0.0",
				},
			},
		}
	case "ping":
		return rpcResp{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return rpcResp{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": []map[string]any{
					{
						"name":        "search_photos",
						"description": "Search the organized photo library by keywords (description, filename, camera, tags), category (photo/info/parking/junk), focus, quality, or year.",
						"inputSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"query":       map[string]any{"type": "string", "description": "Space-separated keywords to match against description, path, tags, camera"},
								"category":    map[string]any{"type": "string", "enum": []string{"photo", "info", "parking", "junk"}},
								"focus":       map[string]any{"type": "string", "enum": []string{"sharp", "soft", "blurry"}},
								"min_quality": map[string]any{"type": "integer", "minimum": 1, "maximum": 5},
								"year":        map[string]any{"type": "string", "description": "4-digit year filter, e.g. 2019"},
								"limit":       map[string]any{"type": "integer", "default": 25, "maximum": 100},
							},
						},
					},
					{
						"name":        "library_stats",
						"description": "Return summary counts of total photos, triaged photos, highlights, and counts by category.",
						"inputSchema": map[string]any{
							"type":       "object",
							"properties": map[string]any{},
						},
					},
				},
			},
		}
	case "tools/call":
		var call struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &call); err != nil {
			return rpcResp{JSONRPC: "2.0", ID: req.ID, Error: &rpcErr{Code: -32602, Message: err.Error()}}
		}
		switch call.Name {
		case "search_photos":
			var p SearchParams
			if len(call.Arguments) > 0 {
				_ = json.Unmarshal(call.Arguments, &p)
			}
			res, err := idx.search(p)
			if err != nil {
				return toolError(req.ID, err)
			}
			b, _ := json.MarshalIndent(res, "", "  ")
			return toolText(req.ID, fmt.Sprintf("Found %d matching photos:\n%s", len(res), string(b)))
		case "library_stats":
			st, err := idx.stats()
			if err != nil {
				return toolError(req.ID, err)
			}
			b, _ := json.MarshalIndent(st, "", "  ")
			return toolText(req.ID, string(b))
		default:
			return rpcResp{JSONRPC: "2.0", ID: req.ID, Error: &rpcErr{Code: -32601, Message: "unknown tool: " + call.Name}}
		}
	default:
		return rpcResp{JSONRPC: "2.0", ID: req.ID, Error: &rpcErr{Code: -32601, Message: "method not found: " + req.Method}}
	}
}

func toolText(id json.RawMessage, text string) rpcResp {
	return rpcResp{
		JSONRPC: "2.0",
		ID:      id,
		Result: map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": text},
			},
		},
	}
}

func toolError(id json.RawMessage, err error) rpcResp {
	return rpcResp{
		JSONRPC: "2.0",
		ID:      id,
		Result: map[string]any{
			"isError": true,
			"content": []map[string]any{
				{"type": "text", "text": err.Error()},
			},
		},
	}
}
