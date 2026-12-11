package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const defaultEndpoint = "https://www.forusers.com/api/backups"

type DirStat struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	Files int    `json:"files"`
}

type ProfileConfig struct {
	Source          string   `json:"source,omitempty"`
	ExcludeFile     string   `json:"exclude_file,omitempty"`
	ExcludePatterns []string `json:"exclude_patterns,omitempty"`
	ScheduleExpr    string   `json:"schedule_expr,omitempty"`
	Retention       string   `json:"retention,omitempty"`
}

type BackupReport struct {
	Host             string         `json:"host"`
	Profile          string         `json:"profile"`
	Repo             string         `json:"repo"`
	Status           string         `json:"status"`
	SnapshotID       string         `json:"snapshot_id,omitempty"`
	SnapshotTime     time.Time      `json:"snapshot_time,omitempty"`
	ReportedAt       time.Time      `json:"reported_at"`
	DurationSec      float64        `json:"duration_sec,omitempty"`
	FilesTotal       int            `json:"files_total,omitempty"`
	FilesNew         int            `json:"files_new,omitempty"`
	FilesChanged     int            `json:"files_changed,omitempty"`
	FilesUnmodified  int            `json:"files_unmodified,omitempty"`
	TotalBytes       int64          `json:"total_bytes,omitempty"`
	AddedBytes       int64          `json:"added_bytes,omitempty"`
	AddedPackedBytes int64          `json:"added_packed_bytes,omitempty"`
	RepoBytes        int64          `json:"repo_bytes,omitempty"`
	DiskFreeBytes    int64          `json:"disk_free_bytes,omitempty"`
	DiskTotalBytes   int64          `json:"disk_total_bytes,omitempty"`
	Schedule         string         `json:"schedule"`
	Config           *ProfileConfig `json:"config,omitempty"`
	TopDirs          []DirStat      `json:"top_dirs,omitempty"`
	Error            string         `json:"error,omitempty"`
}

type resticSnapshotSummary struct {
	BackupStart         time.Time `json:"backup_start"`
	BackupEnd           time.Time `json:"backup_end"`
	FilesNew            int       `json:"files_new"`
	FilesChanged        int       `json:"files_changed"`
	FilesUnmodified     int       `json:"files_unmodified"`
	DataAdded           int64     `json:"data_added"`
	DataAddedPacked     int64     `json:"data_added_packed"`
	TotalBytesProcessed int64     `json:"total_bytes_processed"`
}

type resticSnapshot struct {
	ShortID string                 `json:"short_id"`
	ID      string                 `json:"id"`
	Time    time.Time              `json:"time"`
	Paths   []string               `json:"paths"`
	Summary *resticSnapshotSummary `json:"summary"`
}

// ParseLatestSnapshot parses `restic snapshots --latest 1 --json` output.
func ParseLatestSnapshot(data []byte) (*resticSnapshot, error) {
	var snaps []resticSnapshot
	if err := json.Unmarshal(data, &snaps); err != nil {
		return nil, fmt.Errorf("parse restic snapshots JSON: %w", err)
	}
	if len(snaps) == 0 {
		return nil, nil
	}
	s := snaps[len(snaps)-1]
	if s.ShortID == "" && len(s.ID) >= 8 {
		s.ShortID = s.ID[:8]
	}
	return &s, nil
}

// ParseDFBytes parses `df -B1 <path>` output and returns (total, used, free).
func ParseDFBytes(output string) (total, used, free int64, err error) {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) < 2 {
		return 0, 0, 0, fmt.Errorf("unexpected df output: %q", output)
	}
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 4 {
		return 0, 0, 0, fmt.Errorf("unexpected df columns: %q", lines[len(lines)-1])
	}
	total, err = strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("parse df total: %w", err)
	}
	used, err = strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("parse df used: %w", err)
	}
	free, err = strconv.ParseInt(fields[3], 10, 64)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("parse df free: %w", err)
	}
	return total, used, free, nil
}

func queryDiskSpace(repo string) (total, used, free int64, err error) {
	if strings.HasPrefix(repo, "sftp:") {
		rest := strings.TrimPrefix(repo, "sftp:")
		parts := strings.SplitN(rest, ":", 2)
		if len(parts) != 2 {
			return 0, 0, 0, fmt.Errorf("invalid sftp repo: %s", repo)
		}
		targetHost, remotePath := parts[0], parts[1]
		out, err := exec.Command("ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10",
			targetHost, "df", "-B1", filepath.Dir(remotePath)).Output()
		if err != nil {
			return 0, 0, 0, fmt.Errorf("remote df on %s: %w", targetHost, err)
		}
		return ParseDFBytes(string(out))
	}
	out, err := exec.Command("df", "-B1", filepath.Dir(repo)).Output()
	if err != nil {
		return 0, 0, 0, fmt.Errorf("local df on %s: %w", repo, err)
	}
	return ParseDFBytes(string(out))
}

func loadSecret(flagVal string) (string, error) {
	if flagVal != "" {
		return flagVal, nil
	}
	if env := strings.TrimSpace(os.Getenv("FORUSERS_BACKUPS_SECRET")); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err == nil {
		if b, err := os.ReadFile(filepath.Join(home, ".config", "forusers-backups-secret")); err == nil {
			if s := strings.TrimSpace(string(b)); s != "" {
				return s, nil
			}
		}
	}
	return "", fmt.Errorf("backups API secret not found (set FORUSERS_BACKUPS_SECRET or ~/.config/forusers-backups-secret)")
}

func postReport(endpoint, secret string, rep BackupReport) error {
	body, err := json.Marshal(rep)
	if err != nil {
		return fmt.Errorf("marshal report: %w", err)
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Backups-Secret", secret)

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w", endpoint, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("POST %s returned HTTP %d: %s", endpoint, resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return nil
}

func main() {
	profile := flag.String("profile", os.Getenv("PROFILE_NAME"), "resticprofile profile name")
	repo := flag.String("repo", os.Getenv("RESTIC_REPOSITORY"), "restic repository")
	passFile := flag.String("password-file", os.Getenv("RESTIC_PASSWORD_FILE"), "restic password file")
	schedule := flag.String("schedule", "daily", "schedule label (daily, weekly, manual)")
	endpoint := flag.String("endpoint", defaultEndpoint, "forusers.com /api/backups URL")
	secretFlag := flag.String("secret", "", "API secret (overrides env/file)")
	errMsg := flag.String("error", os.Getenv("ERROR"), "error message if backup failed")
	dryRun := flag.Bool("dry-run", false, "print JSON report without POSTing")
	flag.Parse()

	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown"
	}
	if *profile == "" || *repo == "" {
		fmt.Fprintln(os.Stderr, "error: -profile and -repo (or PROFILE_NAME / RESTIC_REPOSITORY) are required")
		os.Exit(1)
	}
	if *passFile == "" {
		home, _ := os.UserHomeDir()
		*passFile = filepath.Join(home, ".config", "restic-password")
	}

	rep := BackupReport{
		Host:       host,
		Profile:    *profile,
		Repo:       *repo,
		Status:     "ok",
		ReportedAt: time.Now().UTC(),
		Schedule:   *schedule,
	}

	if *errMsg != "" {
		rep.Status = "error"
		rep.Error = enrichErrorWithJournal(*profile, *errMsg)
	} else {
		snapOut, err := exec.Command("restic", "-r", *repo, "--password-file", *passFile,
			"snapshots", "--latest", "1", "--json").Output()
		if err != nil {
			rep.Status = "error"
			rep.Error = fmt.Sprintf("restic snapshots failed: %v", err)
		} else if snap, err := ParseLatestSnapshot(snapOut); err != nil {
			rep.Status = "error"
			rep.Error = err.Error()
		} else if snap != nil {
			rep.SnapshotID = snap.ShortID
			rep.SnapshotTime = snap.Time
			if snap.Summary != nil {
				rep.FilesNew = snap.Summary.FilesNew
				rep.FilesChanged = snap.Summary.FilesChanged
				rep.FilesUnmodified = snap.Summary.FilesUnmodified
				rep.FilesTotal = snap.Summary.FilesNew + snap.Summary.FilesChanged + snap.Summary.FilesUnmodified
				rep.TotalBytes = snap.Summary.TotalBytesProcessed
				rep.AddedBytes = snap.Summary.DataAdded
				rep.AddedPackedBytes = snap.Summary.DataAddedPacked
				if !snap.Summary.BackupStart.IsZero() && snap.Summary.BackupEnd.After(snap.Summary.BackupStart) {
					rep.DurationSec = snap.Summary.BackupEnd.Sub(snap.Summary.BackupStart).Seconds()
				}
			}
			rootPath := "/home/scott"
			if len(snap.Paths) > 0 && snap.Paths[0] != "" {
				rootPath = snap.Paths[0]
			}
			if dirs, err := queryTopDirs(*repo, *passFile, snap.ShortID, rootPath, 10); err == nil && len(dirs) > 0 {
				rep.TopDirs = dirs
			}
		}
	}

	if cfg := queryProfileConfig(*profile); cfg != nil {
		rep.Config = cfg
	}

	if total, used, free, err := queryDiskSpace(*repo); err == nil {
		rep.DiskTotalBytes = total
		rep.RepoBytes = used
		rep.DiskFreeBytes = free
	}

	if *dryRun {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return
	}

	secret, err := loadSecret(*secretFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	if err := postReport(*endpoint, secret, rep); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	fmt.Printf("Reported %s/%s (%s) to %s\n", rep.Host, rep.Profile, rep.Status, *endpoint)
}

// ParseTopDirs aggregates file sizes and counts by top-level entry under rootPath from `restic ls --json`.
func ParseTopDirs(r io.Reader, rootPath string, limit int) ([]DirStat, error) {
	prefix := strings.TrimRight(rootPath, "/") + "/"
	type agg struct {
		bytes int64
		files int
	}
	byName := make(map[string]*agg)

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var node struct {
			StructType string `json:"struct_type"`
			Type       string `json:"type"`
			Path       string `json:"path"`
			Size       int64  `json:"size"`
		}
		if err := json.Unmarshal(line, &node); err != nil {
			continue
		}
		if node.StructType != "node" || node.Type != "file" || !strings.HasPrefix(node.Path, prefix) {
			continue
		}
		rel := strings.TrimPrefix(node.Path, prefix)
		top, _, hasSlash := strings.Cut(rel, "/")
		if !hasSlash || top == "" {
			continue
		}
		a := byName[top]
		if a == nil {
			a = &agg{}
			byName[top] = a
		}
		a.bytes += node.Size
		a.files++
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}

	stats := make([]DirStat, 0, len(byName))
	for name, a := range byName {
		stats = append(stats, DirStat{Name: name, Bytes: a.bytes, Files: a.files})
	}
	sort.Slice(stats, func(i, j int) bool {
		return stats[i].Bytes > stats[j].Bytes
	})
	if limit > 0 && len(stats) > limit {
		stats = stats[:limit]
	}
	return stats, nil
}

func queryTopDirs(repo, passFile, snapID, rootPath string, limit int) ([]DirStat, error) {
	cmd := exec.Command("restic", "-r", repo, "--password-file", passFile, "ls", snapID, "--json")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	stats, parseErr := ParseTopDirs(stdout, rootPath, limit)
	waitErr := cmd.Wait()
	if parseErr != nil {
		return nil, parseErr
	}
	if waitErr != nil {
		return nil, waitErr
	}
	return stats, nil
}

// ParseResticrofileShow extracts source, exclude file, schedule, and retention from `resticprofile -n <profile> show`.
func ParseResticprofileShow(output, profile string) *ProfileConfig {
	cfg := &ProfileConfig{}
	var section string
	var retParts []string
	backupHeader := "schedule backup@" + profile + ":"

	for _, raw := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if !strings.HasPrefix(raw, " ") && strings.HasSuffix(trimmed, ":") {
			section = trimmed
			continue
		}
		if strings.HasPrefix(raw, "    ") && !strings.HasPrefix(raw, "        ") && strings.HasSuffix(trimmed, ":") {
			section = trimmed
			continue
		}
		k, v, ok := strings.Cut(trimmed, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch {
		case section == "backup:" && k == "source":
			cfg.Source = v
		case section == "backup:" && k == "exclude-file":
			cfg.ExcludeFile = v
		case section == backupHeader && k == "at":
			cfg.ScheduleExpr = v
		case (section == "retention:" || section == "forget:") && (strings.HasPrefix(k, "keep-") || k == "prune"):
			retParts = append(retParts, fmt.Sprintf("%s: %s", k, v))
		}
	}
	if len(retParts) > 0 {
		cfg.Retention = strings.Join(retParts, ", ")
	}
	if cfg.Source == "" && cfg.ScheduleExpr == "" && cfg.Retention == "" {
		return nil
	}
	if cfg.ExcludeFile != "" {
		cfg.ExcludePatterns = readExcludePatterns(cfg.ExcludeFile)
	}
	return cfg
}

func readExcludePatterns(path string) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, raw := range strings.Split(string(b), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	return out
}

// ExtractJournalError pulls the relevant error lines from recent journalctl output for a failed backup.
func ExtractJournalError(journalOut, baseErr string) string {
	var kept []string
	for _, raw := range strings.Split(journalOut, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" ||
			strings.HasPrefix(line, "Starting ") ||
			strings.HasPrefix(line, "Started ") ||
			strings.HasPrefix(line, "Reported ") ||
			strings.Contains(line, "starting 'backup'") {
			continue
		}
		kept = append(kept, line)
	}
	if len(kept) == 0 {
		return baseErr
	}
	if len(kept) > 8 {
		kept = kept[len(kept)-8:]
	}
	combined := baseErr + "\n" + strings.Join(kept, "\n")
	if len(combined) > 1500 {
		combined = combined[:1500] + "..."
	}
	return combined
}

func enrichErrorWithJournal(profile, baseErr string) string {
	unit := "resticprofile-backup@profile-" + profile + ".service"
	out, err := exec.Command("journalctl", "--user", "-u", unit, "--since", "-10m", "-n", "15", "--no-pager", "-o", "cat").Output()
	if err != nil {
		return baseErr
	}
	return ExtractJournalError(string(out), baseErr)
}

func queryProfileConfig(profile string) *ProfileConfig {
	bin := "resticprofile"
	if home, err := os.UserHomeDir(); err == nil {
		cand := filepath.Join(home, ".local", "bin", "resticprofile")
		if _, err := os.Stat(cand); err == nil {
			bin = cand
		}
	}
	out, err := exec.Command(bin, "-n", profile, "show").Output()
	if err != nil {
		return nil
	}
	return ParseResticprofileShow(string(out), profile)
}
