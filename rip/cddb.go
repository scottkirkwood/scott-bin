package main

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

const gnudbURL = "http://gnudb.gnudb.org/~cddb/cddb.cgi"

type cddbQueryHit struct {
	Category string
	DiscID   string
	Title    string
}

type cddbEntry struct {
	Category string
	DiscID   string
	DTitle   string
	DYear    string
	DGenre   string
	Tracks   []string
	RawBody  string
}

type cddbGroup struct {
	Entry cddbEntry
	Count int
}

// parseCDDBQuery parses a CDDB query response (200, 210, 211, or 202).
func parseCDDBQuery(body string) ([]cddbQueryHit, error) {
	lines := splitCDDBLines(body)
	if len(lines) == 0 {
		return nil, fmt.Errorf("empty CDDB query response")
	}
	statusLine := lines[0]
	fields := strings.Fields(statusLine)
	if len(fields) == 0 {
		return nil, fmt.Errorf("malformed CDDB status line: %q", statusLine)
	}
	code := fields[0]
	switch code {
	case "200":
		if len(fields) < 4 {
			return nil, fmt.Errorf("malformed 200 CDDB line: %q", statusLine)
		}
		return []cddbQueryHit{{
			Category: fields[1],
			DiscID:   fields[2],
			Title:    strings.Join(fields[3:], " "),
		}}, nil
	case "210", "211":
		var hits []cddbQueryHit
		for _, line := range lines[1:] {
			if line == "." {
				break
			}
			f := strings.Fields(line)
			if len(f) < 3 {
				continue
			}
			hits = append(hits, cddbQueryHit{
				Category: f[0],
				DiscID:   f[1],
				Title:    strings.Join(f[2:], " "),
			})
		}
		return hits, nil
	case "202":
		return nil, nil
	default:
		return nil, fmt.Errorf("CDDB query returned %q", statusLine)
	}
}

// parseCDDBRead parses a CDDB read response (210 ...) into a cddbEntry.
func parseCDDBRead(category, discID, body string) (cddbEntry, error) {
	lines := splitCDDBLines(body)
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "210") {
		first := ""
		if len(lines) > 0 {
			first = lines[0]
		}
		return cddbEntry{}, fmt.Errorf("unexpected CDDB read status: %q", first)
	}

	var rawLines []string
	trackMap := make(map[int]string)
	maxTrack := -1
	var dtitle, dyear, dgenre string

	for _, line := range lines[1:] {
		if line == "." {
			break
		}
		rawLines = append(rawLines, line)
		if strings.HasPrefix(line, "#") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := line[:eq]
		val := line[eq+1:]
		switch {
		case key == "DTITLE":
			dtitle += val
		case key == "DYEAR":
			dyear += val
		case key == "DGENRE":
			dgenre += val
		case strings.HasPrefix(key, "TTITLE"):
			idx, err := strconv.Atoi(strings.TrimPrefix(key, "TTITLE"))
			if err == nil && idx >= 0 {
				trackMap[idx] += val
				if idx > maxTrack {
					maxTrack = idx
				}
			}
		}
	}

	tracks := make([]string, 0, maxTrack+1)
	for i := 0; i <= maxTrack; i++ {
		tracks = append(tracks, strings.TrimSpace(trackMap[i]))
	}

	return cddbEntry{
		Category: category,
		DiscID:   discID,
		DTitle:   strings.TrimSpace(dtitle),
		DYear:    strings.TrimSpace(dyear),
		DGenre:   strings.TrimSpace(dgenre),
		Tracks:   tracks,
		RawBody:  strings.Join(rawLines, "\n") + "\n",
	}, nil
}

// deduplicateCDDBEntries collapses identical tracklists and sorts by submission count descending.
func deduplicateCDDBEntries(entries []cddbEntry) []cddbGroup {
	bySig := make(map[string]int)
	var groups []cddbGroup

	for _, e := range entries {
		sig := e.DTitle + "\x00" + strings.Join(e.Tracks, "\x00")
		if idx, ok := bySig[sig]; ok {
			groups[idx].Count++
			continue
		}
		bySig[sig] = len(groups)
		groups = append(groups, cddbGroup{Entry: e, Count: 1})
	}

	sort.SliceStable(groups, func(i, j int) bool {
		return groups[i].Count > groups[j].Count
	})
	return groups
}

func splitCDDBLines(body string) []string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.TrimRight(body, "\n")
	if body == "" {
		return nil
	}
	return strings.Split(body, "\n")
}

func fetchCDDBGroups(discidLine string) (string, []cddbGroup, error) {
	fields := strings.Fields(discidLine)
	if len(fields) < 4 {
		return "", nil, fmt.Errorf("invalid cd-discid output: %q", discidLine)
	}
	discID := fields[0]
	cmdStr := "cddb query " + strings.Join(fields, " ")

	client := &http.Client{Timeout: 15 * time.Second}
	qBody, err := callCDDB(client, cmdStr)
	if err != nil {
		return discID, nil, err
	}
	hits, err := parseCDDBQuery(qBody)
	if err != nil {
		return discID, nil, err
	}
	if len(hits) == 0 {
		return discID, nil, nil
	}

	var entries []cddbEntry
	for _, h := range hits {
		rBody, err := callCDDB(client, fmt.Sprintf("cddb read %s %s", h.Category, h.DiscID))
		if err != nil {
			continue
		}
		entry, err := parseCDDBRead(h.Category, h.DiscID, rBody)
		if err != nil {
			continue
		}
		entries = append(entries, entry)
	}
	return discID, deduplicateCDDBEntries(entries), nil
}

func callCDDB(client *http.Client, cddbCmd string) (string, error) {
	u := fmt.Sprintf("%s?cmd=%s&hello=%s&proto=6",
		gnudbURL,
		url.QueryEscape(cddbCmd),
		url.QueryEscape("scott nautica rip 1.0"),
	)
	resp, err := client.Get(u)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("gnudb HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// chooseAndStageCDDB queries gnudb, shows deduplicated/consensus choices, and writes the chosen
// entry to thor:~/.cddb/<discid> so abcde uses it directly. Returns true if an entry was staged.
func chooseAndStageCDDB(cfg config) (string, bool, error) {
	out, err := exec.Command("ssh", cfg.host, shellJoin([]string{"cd-discid", cfg.device})).Output()
	if err != nil {
		return "", false, fmt.Errorf("cd-discid on %s failed: %w", cfg.host, err)
	}
	discidLine := strings.TrimSpace(string(out))

	discID, groups, err := fetchCDDBGroups(discidLine)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: CDDB pre-lookup failed (%v); falling back to abcde\n", err)
		return discID, false, nil
	}
	if len(groups) == 0 {
		return discID, false, nil
	}

	fmt.Printf("\nCDDB matches (deduplicated, sorted by consensus):\n")
	for i, g := range groups {
		subWord := "submission"
		if g.Count > 1 {
			subWord = "submissions"
		}
		meta := g.Entry.DTitle
		if g.Entry.DYear != "" {
			meta += " (" + g.Entry.DYear + ")"
		}
		fmt.Printf("[%d] %s  [%d %s]\n", i+1, meta, g.Count, subWord)
		for tIdx, tr := range g.Entry.Tracks {
			fmt.Printf("    %2d: %s\n", tIdx+1, tr)
		}
	}

	choice := 1
	if !cfg.nonInteractive {
		fmt.Printf("Select CDDB entry [1-%d, 0 for manual/abcde, default 1]: ", len(groups))
		reader := bufio.NewReader(os.Stdin)
		line, _ := reader.ReadString('\n')
		line = strings.TrimSpace(line)
		if line != "" {
			n, err := strconv.Atoi(line)
			if err != nil || n < 0 || n > len(groups) {
				return discID, false, fmt.Errorf("invalid selection %q", line)
			}
			choice = n
		}
	}
	if choice == 0 {
		return discID, false, nil
	}

	selected := groups[choice-1].Entry
	remoteCmd := fmt.Sprintf("mkdir -p /home/scott/.cddb && cat > %s", shellQuote("/home/scott/.cddb/"+discID))
	writeCmd := exec.Command("ssh", cfg.host, remoteCmd)
	writeCmd.Stdin = strings.NewReader(selected.RawBody)
	if out, err := writeCmd.CombinedOutput(); err != nil {
		return discID, false, fmt.Errorf("write ~/.cddb/%s on %s: %w (%s)", discID, cfg.host, err, strings.TrimSpace(string(out)))
	}
	return discID, true, nil
}
