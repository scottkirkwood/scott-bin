package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type config struct {
	host           string
	device         string
	title          string
	track          int
	preset         string
	musicDir       string
	moviesDir      string
	dvdDir         string
	historyPath    string
	yes            bool
	dryRun         bool
	nonInteractive bool
	noDvdnav       bool
	keepDVD        bool
}

type dvdInfo struct {
	DiscTitle    string
	LongestTrack int
}

var (
	reDiscTitle    = regexp.MustCompile(`(?m)^Disc Title:\s*(.+)$`)
	reLongestTrack = regexp.MustCompile(`(?m)^Longest track:\s*(\d+)`)
	reTrackLength  = regexp.MustCompile(`(?m)^Title:\s*(\d+),\s*Length:\s*(\d+):(\d+):(\d+)`)
)

func main() {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error resolving home dir: %v\n", err)
		os.Exit(1)
	}

	var cfg config
	flag.StringVar(&cfg.host, "host", "thor", "remote host with optical drive")
	flag.StringVar(&cfg.device, "device", "/dev/sr0", "optical drive device on remote host")
	flag.StringVar(&cfg.title, "title", "", "override DVD movie title")
	flag.IntVar(&cfg.track, "track", 0, "override DVD title track number (0 = longest)")
	flag.StringVar(&cfg.preset, "preset", "HQ 480p30 Surround", "HandBrakeCLI preset for DVDs")
	flag.StringVar(&cfg.musicDir, "music-dir", filepath.Join(home, "Music"), "local music destination directory")
	flag.StringVar(&cfg.moviesDir, "movies-dir", filepath.Join(home, "Videos", "Movies"), "local DVD movies destination directory")
	flag.StringVar(&cfg.dvdDir, "dvd-dir", "", "encode from an already-copied local DVD folder instead of thor")
	flag.StringVar(&cfg.historyPath, "history", filepath.Join(home, "Documents", "ripped-history.tsv"), "TSV log of ripped CDs and DVDs")
	flag.BoolVar(&cfg.yes, "yes", false, "automatically link duplicate tracks without prompting")
	flag.BoolVar(&cfg.dryRun, "dry-run", false, "preview actions without modifying files")
	flag.BoolVar(&cfg.nonInteractive, "non-interactive", false, "pass -N to abcde (accept default CDDB/MusicBrainz match)")
	flag.BoolVar(&cfg.noDvdnav, "no-dvdnav", false, "pass --no-dvdnav to HandBrakeCLI (useful for multi-angle DVDs)")
	flag.BoolVar(&cfg.keepDVD, "keep-dvd", false, "keep the copied /tmp/rip-dvd/<Title> folder after encoding")
	flag.Parse()

	args := flag.Args()
	if len(args) > 0 && (args[0] == "dedupe" || args[0] == "preview") {
		sub := args[0]
		_ = flag.CommandLine.Parse(args[1:])
		if sub == "dedupe" {
			if err := runDedupeCmd(cfg, flag.Args()); err != nil {
				fmt.Fprintf(os.Stderr, "dedupe failed: %v\n", err)
				os.Exit(1)
			}
			return
		}
		if err := runPreviewCmd(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "preview failed: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if err := runRip(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "rip failed: %v\n", err)
		os.Exit(1)
	}
}

func runDedupeCmd(cfg config, albumArgs []string) error {
	if len(albumArgs) == 0 {
		return fmt.Errorf("usage: rip dedupe <album-dir> [album-dir...]")
	}
	matches, err := findDuplicates(cfg.musicDir, albumArgs)
	if err != nil {
		return err
	}
	return handleDuplicateMatches(cfg, matches)
}

func runPreviewCmd(cfg config) error {
	discType, dvdOut, err := detectDisc(cfg.host, cfg.device)
	if err != nil {
		return err
	}
	if discType != "dvd" {
		return fmt.Errorf("expected a video DVD in %s:%s, detected %s", cfg.host, cfg.device, discType)
	}
	info, err := parseLSDVD(dvdOut)
	if err != nil {
		return err
	}
	title := resolveDVDTitle(cfg.title, info.DiscTitle)
	safeTitle := sanitizeFilename(title)
	printLSDVDTitles(cfg.host, cfg.device, dvdOut)

	if cfg.dryRun {
		localDVDDir := filepath.Join(os.TempDir(), "rip-dvd", safeTitle)
		fmt.Printf("[dry-run] would copy DVD to %s and launch vlc\n", localDVDDir)
		return nil
	}

	localDVDDir, err := copyDVDFromThor(cfg, safeTitle, false)
	if err != nil {
		return err
	}
	fmt.Printf("Copied DVD to %s\n", localDVDDir)
	fmt.Printf("When you're ready to encode a track, run:\n  rip -dvd-dir %q -track <N> -title %q\n", localDVDDir, title)
	fmt.Printf("Opening VLC...\n")

	vlcCmd := exec.Command("vlc", localDVDDir)
	vlcCmd.Stdout = os.Stdout
	vlcCmd.Stderr = os.Stderr
	return vlcCmd.Run()
}

func runRip(cfg config) error {
	if cfg.dvdDir != "" {
		return ripLocalDVD(cfg)
	}
	discType, dvdOut, err := detectDisc(cfg.host, cfg.device)
	if err != nil {
		return err
	}

	switch discType {
	case "dvd":
		return ripDVD(cfg, dvdOut)
	case "cd":
		return ripCD(cfg)
	default:
		return fmt.Errorf("unsupported disc type %q", discType)
	}
}

func detectDisc(host, device string) (string, string, error) {
	// Try lsdvd first; if it succeeds, the disc is a video DVD.
	cmd := exec.Command("ssh", host, "lsdvd", device)
	var out bytes.Buffer
	var errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err == nil && strings.Contains(out.String(), "Title:") {
		return "dvd", out.String(), nil
	}

	// Otherwise check for an audio CD with cdparanoia.
	cdCmd := exec.Command("ssh", host, "cdparanoia", "-Q", "-d", device)
	var cdErr bytes.Buffer
	cdCmd.Stdout = &bytes.Buffer{}
	cdCmd.Stderr = &cdErr
	if err := cdCmd.Run(); err == nil {
		return "cd", "", nil
	}

	return "", "", fmt.Errorf("no audio CD or video DVD detected in %s:%s (lsdvd: %s; cdparanoia: %s)",
		host, device, strings.TrimSpace(errBuf.String()), strings.TrimSpace(cdErr.String()))
}

func ripCD(cfg config) error {
	fmt.Printf("Detected Audio CD on %s:%s — looking up CDDB metadata...\n", cfg.host, cfg.device)
	if cfg.dryRun {
		fmt.Printf("[dry-run] would query gnudb, run abcde on %s, and rsync to %s\n", cfg.host, cfg.musicDir)
		return nil
	}

	discID, staged, err := chooseAndStageCDDB(cfg)
	if err != nil {
		return err
	}
	if discID != "" {
		// Clear any stale temp dir from an interrupted previous run of this disc.
		_ = exec.Command("ssh", cfg.host, shellJoin([]string{"rm", "-r", "/home/scott/rip-staging/tmp/abcde." + discID})+" 2>/dev/null || true").Run()
	}

	remoteArgs := []string{"abcde", "-d", cfg.device, "-w", "Ripped to FLAC"}
	if cfg.nonInteractive || staged {
		remoteArgs = append(remoteArgs, "-N")
	}
	cmd := exec.Command("ssh", "-t", cfg.host, shellJoin(remoteArgs))
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("abcde on %s failed: %w", cfg.host, err)
	}

	// Discover the newly ripped album directories in staging on thor.
	listCmd := exec.Command("ssh", cfg.host, "find", "/home/scott/rip-staging/music", "-mindepth", "2", "-maxdepth", "2", "-type", "d")
	listOut, err := listCmd.Output()
	if err != nil {
		return fmt.Errorf("list staged albums on %s: %w", cfg.host, err)
	}
	var albumDirs []string
	for _, line := range strings.Split(strings.TrimSpace(string(listOut)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		rel, err := filepath.Rel("/home/scott/rip-staging/music", line)
		if err != nil {
			continue
		}
		albumDirs = append(albumDirs, filepath.Join(cfg.musicDir, rel))
	}
	if len(albumDirs) == 0 {
		return fmt.Errorf("no ripped album directories found in %s:/home/scott/rip-staging/music", cfg.host)
	}

	if err := os.MkdirAll(cfg.musicDir, 0755); err != nil {
		return err
	}

	fmt.Printf("Syncing ripped FLAC album(s) to %s...\n", cfg.musicDir)
	rsyncCmd := exec.Command("rsync", "-av", "--progress",
		fmt.Sprintf("%s:/home/scott/rip-staging/music/", cfg.host),
		strings.TrimRight(cfg.musicDir, "/")+"/")
	rsyncCmd.Stdout = os.Stdout
	rsyncCmd.Stderr = os.Stderr
	if err := rsyncCmd.Run(); err != nil {
		return fmt.Errorf("rsync music from %s failed: %w", cfg.host, err)
	}

	cleanCmd := exec.Command("ssh", cfg.host, "find", "/home/scott/rip-staging/music", "-mindepth", "1", "-delete")
	if out, err := cleanCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("cleanup staging on %s failed: %w (%s)", cfg.host, err, strings.TrimSpace(string(out)))
	}

	matches, err := findDuplicates(cfg.musicDir, albumDirs)
	if err != nil {
		return fmt.Errorf("duplicate scan failed: %w", err)
	}
	if err := handleDuplicateMatches(cfg, matches); err != nil {
		return err
	}
	for _, albumDir := range albumDirs {
		label := filepath.Base(filepath.Dir(albumDir)) + " / " + filepath.Base(albumDir)
		if err := appendHistory(cfg.historyPath, "cd", label, albumDir, "flac"); err != nil {
			return fmt.Errorf("write rip history: %w", err)
		}
	}
	return nil
}

func handleDuplicateMatches(cfg config, matches []DuplicateMatch) error {
	if len(matches) == 0 {
		fmt.Println("No duplicate tracks found in", cfg.musicDir)
		return nil
	}

	fmt.Printf("\nFound %d duplicate track(s) in %s:\n", len(matches), cfg.musicDir)
	for _, m := range matches {
		fmt.Printf("  %s\n    -> symlink %s -> %s\n", m.ExistingPath, m.LinkPath, m.RelTarget)
	}

	if cfg.dryRun {
		fmt.Println("[dry-run] no duplicates modified")
		return nil
	}

	if !cfg.yes {
		fmt.Print("Replace these duplicate files with symlinks to the ripped FLACs? [y/N]: ")
		reader := bufio.NewReader(os.Stdin)
		ans, _ := reader.ReadString('\n')
		ans = strings.ToLower(strings.TrimSpace(ans))
		if ans != "y" && ans != "yes" {
			fmt.Println("Skipped duplicate linking.")
			return nil
		}
	}

	if err := applyDuplicateLinks(cfg.musicDir, matches); err != nil {
		return err
	}
	fmt.Printf("Linked %d duplicate track(s).\n", len(matches))
	return nil
}

func resolveDVDTitle(override, discTitle string) string {
	if override != "" {
		return override
	}
	if cleaned := cleanMovieTitle(discTitle); cleaned != "" {
		return cleaned
	}
	return "DVD_Rip"
}

func printLSDVDTitles(host, device, lsdvdOut string) {
	fmt.Printf("DVD titles on %s:%s:\n", host, device)
	for _, line := range strings.Split(strings.TrimSpace(lsdvdOut), "\n") {
		if strings.HasPrefix(line, "Title:") || strings.HasPrefix(line, "Longest track:") {
			fmt.Println(" ", line)
		}
	}
}

func copyDVDFromThor(cfg config, safeTitle string, ejectDisc bool) (string, error) {
	remoteDVDDir := "/home/scott/rip-staging/dvd/" + safeTitle
	localDVDDir := filepath.Join(os.TempDir(), "rip-dvd", safeTitle)

	dvdbackupArgs := []string{
		"dvdbackup", "-M", "-p",
		"-i", cfg.device,
		"-o", "/home/scott/rip-staging/dvd",
		"-n", safeTitle,
	}
	prepCmd := exec.Command("ssh", cfg.host, shellJoin([]string{"rm", "-r", remoteDVDDir})+" 2>/dev/null; mkdir -p /home/scott/rip-staging/dvd && "+shellJoin(dvdbackupArgs))
	prepCmd.Stdout = os.Stdout
	prepCmd.Stderr = os.Stderr
	if err := prepCmd.Run(); err != nil {
		return "", fmt.Errorf("dvdbackup on %s failed: %w", cfg.host, err)
	}

	if ejectDisc {
		ejectCmd := exec.Command("ssh", cfg.host, "eject", cfg.device)
		if out, err := ejectCmd.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "warning: eject failed: %v (%s)\n", err, strings.TrimSpace(string(out)))
		}
	}

	if err := os.MkdirAll(localDVDDir, 0755); err != nil {
		return "", err
	}
	fmt.Printf("Syncing decrypted DVD to %s...\n", localDVDDir)
	rsyncCmd := exec.Command("rsync", "-av", "--progress",
		fmt.Sprintf("%s:%s/", cfg.host, remoteDVDDir),
		strings.TrimRight(localDVDDir, "/")+"/")
	rsyncCmd.Stdout = os.Stdout
	rsyncCmd.Stderr = os.Stderr
	if err := rsyncCmd.Run(); err != nil {
		return "", fmt.Errorf("rsync DVD from %s failed: %w", cfg.host, err)
	}

	cleanCmd := exec.Command("ssh", cfg.host, shellJoin([]string{"rm", "-r", remoteDVDDir}))
	if out, err := cleanCmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("remove remote staging dir %s failed: %w (%s)", remoteDVDDir, err, strings.TrimSpace(string(out)))
	}
	return localDVDDir, nil
}

func ripLocalDVD(cfg config) error {
	if _, err := os.Stat(cfg.dvdDir); err != nil {
		return fmt.Errorf("dvd-dir %s: %w", cfg.dvdDir, err)
	}
	track := cfg.track
	if track == 0 {
		lsCmd := exec.Command("lsdvd", cfg.dvdDir)
		lsOut, err := lsCmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("lsdvd %s failed: %w (%s)", cfg.dvdDir, err, strings.TrimSpace(string(lsOut)))
		}
		info, err := parseLSDVD(string(lsOut))
		if err != nil {
			return err
		}
		track = info.LongestTrack
	}
	title := cfg.title
	if title == "" {
		title = filepath.Base(filepath.Clean(cfg.dvdDir))
	}
	return encodeLocalDVD(cfg, cfg.dvdDir, title, track, true)
}

func ripDVD(cfg config, lsdvdOut string) error {
	info, err := parseLSDVD(lsdvdOut)
	if err != nil {
		return err
	}
	track := cfg.track
	if track == 0 {
		track = info.LongestTrack
	}
	title := resolveDVDTitle(cfg.title, info.DiscTitle)
	safeTitle := sanitizeFilename(title)
	localDVDDir := filepath.Join(os.TempDir(), "rip-dvd", safeTitle)

	printLSDVDTitles(cfg.host, cfg.device, lsdvdOut)
	fmt.Printf("Copying DVD on %s -> encoding title %d (%q) locally using preset %q...\n",
		cfg.host, track, title, cfg.preset)

	if cfg.dryRun {
		localMoviePath := filepath.Join(cfg.moviesDir, safeTitle, safeTitle+".mkv")
		fmt.Printf("[dry-run] ssh %s dvdbackup -M -p -i %s -o /home/scott/rip-staging/dvd -n %q\n", cfg.host, cfg.device, safeTitle)
		fmt.Printf("[dry-run] HandBrakeCLI -i %q -t %d -o %q --preset=%q --all-audio --subtitle scan,1,2 --subtitle-burned=none\n",
			localDVDDir, track, localMoviePath, cfg.preset)
		return nil
	}

	copiedDir, err := copyDVDFromThor(cfg, safeTitle, true)
	if err != nil {
		return err
	}
	return encodeLocalDVD(cfg, copiedDir, title, track, cfg.keepDVD)
}

func encodeLocalDVD(cfg config, localDVDDir, title string, track int, keepDVD bool) error {
	safeTitle := sanitizeFilename(title)
	outName := safeTitle + ".mkv"
	localMovieDir := filepath.Join(cfg.moviesDir, safeTitle)
	localMoviePath := filepath.Join(localMovieDir, outName)
	localNotePath := filepath.Join(localMovieDir, safeTitle+".md")

	if cfg.dryRun {
		fmt.Printf("[dry-run] HandBrakeCLI -i %q -t %d -o %q --preset=%q --all-audio --subtitle scan,1,2 --subtitle-burned=none\n",
			localDVDDir, track, localMoviePath, cfg.preset)
		return nil
	}

	if err := os.MkdirAll(localMovieDir, 0755); err != nil {
		return err
	}
	hbArgs := []string{
		"-i", localDVDDir,
		"-t", strconv.Itoa(track),
		"-o", localMoviePath,
		"--preset", cfg.preset,
		"--all-audio",
		"--subtitle", "scan,1,2",
		"--subtitle-burned=none",
	}
	if cfg.noDvdnav {
		hbArgs = append(hbArgs, "--no-dvdnav")
	}
	stderrFilter := newLineFilterWriter(os.Stderr, []string{
		"decavsub: track",
		"dvd: Skipping multi-angle cells",
	})
	hbCmd := exec.Command("HandBrakeCLI", hbArgs...)
	hbCmd.Stdout = os.Stdout
	hbCmd.Stderr = stderrFilter
	if err := hbCmd.Run(); err != nil {
		stderrFilter.Flush()
		return fmt.Errorf("HandBrakeCLI failed (if multi-angle DVD, try -no-dvdnav): %w", err)
	}
	stderrFilter.Flush()

	if !keepDVD {
		if err := os.RemoveAll(localDVDDir); err != nil {
			return fmt.Errorf("cleanup local DVD staging %s: %w", localDVDDir, err)
		}
	}

	now := time.Now()
	if err := writeMovieNote(localNotePath, title, track, cfg.preset, cfg.noDvdnav, now); err != nil {
		return fmt.Errorf("write movie note: %w", err)
	}
	details := fmt.Sprintf("preset=%q track=%d no_dvdnav=%t", cfg.preset, track, cfg.noDvdnav)
	if err := appendHistory(cfg.historyPath, "dvd", title, localMoviePath, details); err != nil {
		return fmt.Errorf("write rip history: %w", err)
	}

	fmt.Printf("Saved %s\n", localMoviePath)
	return nil
}

func parseLSDVD(output string) (dvdInfo, error) {
	var info dvdInfo
	if m := reDiscTitle.FindStringSubmatch(output); len(m) == 2 {
		info.DiscTitle = strings.TrimSpace(m[1])
	}
	if m := reLongestTrack.FindStringSubmatch(output); len(m) == 2 {
		n, err := strconv.Atoi(m[1])
		if err == nil && n > 0 {
			info.LongestTrack = n
		}
	}

	// Fallback: pick track with greatest duration if "Longest track:" wasn't printed.
	if info.LongestTrack == 0 {
		bestSecs := -1
		for _, m := range reTrackLength.FindAllStringSubmatch(output, -1) {
			tNum, _ := strconv.Atoi(m[1])
			h, _ := strconv.Atoi(m[2])
			min, _ := strconv.Atoi(m[3])
			sec, _ := strconv.Atoi(m[4])
			total := h*3600 + min*60 + sec
			if total > bestSecs {
				bestSecs = total
				info.LongestTrack = tNum
			}
		}
	}

	if info.LongestTrack == 0 {
		return info, fmt.Errorf("could not determine main DVD track from lsdvd output")
	}
	return info, nil
}

func cleanMovieTitle(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "unknown") {
		return ""
	}
	words := strings.Fields(strings.ReplaceAll(raw, "_", " "))
	for i, w := range words {
		if len(w) > 0 {
			words[i] = strings.ToUpper(w[:1]) + strings.ToLower(w[1:])
		}
	}
	return strings.Join(words, " ")
}

func sanitizeFilename(name string) string {
	name = strings.ReplaceAll(name, "/", "_")
	name = strings.ReplaceAll(name, "\x00", "")
	return strings.TrimSpace(name)
}

func shellQuote(arg string) string {
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

func shellJoin(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	return strings.Join(quoted, " ")
}

type lineFilterWriter struct {
	dst      io.Writer
	suppress []string
	buf      bytes.Buffer
}

func newLineFilterWriter(dst io.Writer, suppress []string) *lineFilterWriter {
	return &lineFilterWriter{dst: dst, suppress: suppress}
}

func (w *lineFilterWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	for {
		line, err := w.buf.ReadString('\n')
		if err != nil {
			// Put partial line back until newline arrives.
			w.buf.WriteString(line)
			break
		}
		if !w.shouldSuppress(line) {
			if _, werr := io.WriteString(w.dst, line); werr != nil {
				return 0, werr
			}
		}
	}
	return len(p), nil
}

func (w *lineFilterWriter) Flush() {
	if w.buf.Len() == 0 {
		return
	}
	line := w.buf.String()
	w.buf.Reset()
	if !w.shouldSuppress(line) {
		_, _ = io.WriteString(w.dst, line)
	}
}

func (w *lineFilterWriter) shouldSuppress(line string) bool {
	for _, s := range w.suppress {
		if strings.Contains(line, s) {
			return true
		}
	}
	return false
}

func writeMovieNote(notePath, title string, track int, preset string, noDvdnav bool, ts time.Time) error {
	opts := "--all-audio --subtitle scan,1,2 --subtitle-burned=none"
	if noDvdnav {
		opts += " --no-dvdnav"
	}
	content := fmt.Sprintf("# %s\n\n- **Ripped:** %s\n- **Source:** DVD (Track %d)\n- **Preset:** `%s`\n- **Options:** `%s`\n- **Container:** MKV\n",
		title, ts.Format("2006-01-02"), track, preset, opts)
	return os.WriteFile(notePath, []byte(content), 0644)
}

func appendHistory(historyPath, kind, title, dest, details string) error {
	if err := os.MkdirAll(filepath.Dir(historyPath), 0755); err != nil {
		return err
	}
	needHeader := false
	if _, err := os.Stat(historyPath); os.IsNotExist(err) {
		needHeader = true
	} else if err != nil {
		return err
	}
	f, err := os.OpenFile(historyPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return err
	}
	defer f.Close()

	if needHeader {
		if _, err := fmt.Fprintln(f, "timestamp\ttype\ttitle\tdestination\tdetails"); err != nil {
			return err
		}
	}
	clean := func(s string) string {
		return strings.NewReplacer("\t", " ", "\n", " ", "\r", " ").Replace(s)
	}
	_, err = fmt.Fprintf(f, "%s\t%s\t%s\t%s\t%s\n",
		time.Now().Format(time.RFC3339),
		clean(kind),
		clean(title),
		clean(dest),
		clean(details),
	)
	return err
}
