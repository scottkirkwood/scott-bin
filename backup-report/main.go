package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const defaultEndpoint = "https://www.forusers.com/api/backups"

type BackupReport struct {
	Host           string    `json:"host"`
	Profile        string    `json:"profile"`
	Repo           string    `json:"repo"`
	Status         string    `json:"status"`
	SnapshotID     string    `json:"snapshot_id,omitempty"`
	SnapshotTime   time.Time `json:"snapshot_time,omitempty"`
	ReportedAt     time.Time `json:"reported_at"`
	FilesTotal     int       `json:"files_total,omitempty"`
	TotalBytes     int64     `json:"total_bytes,omitempty"`
	RepoBytes      int64     `json:"repo_bytes,omitempty"`
	DiskFreeBytes  int64     `json:"disk_free_bytes,omitempty"`
	DiskTotalBytes int64     `json:"disk_total_bytes,omitempty"`
	Schedule       string    `json:"schedule"`
	Error          string    `json:"error,omitempty"`
}

type resticSnapshotSummary struct {
	FilesNew            int   `json:"files_new"`
	FilesChanged        int   `json:"files_changed"`
	FilesUnmodified     int   `json:"files_unmodified"`
	TotalBytesProcessed int64 `json:"total_bytes_processed"`
}

type resticSnapshot struct {
	ShortID string                 `json:"short_id"`
	ID      string                 `json:"id"`
	Time    time.Time              `json:"time"`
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
		rep.Error = *errMsg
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
				rep.FilesTotal = snap.Summary.FilesNew + snap.Summary.FilesChanged + snap.Summary.FilesUnmodified
				rep.TotalBytes = snap.Summary.TotalBytesProcessed
			}
		}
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
