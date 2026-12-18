package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

type palette struct {
	bold, green, yellow, red, cyan, dim, reset string
}

func newPalette() palette {
	if os.Getenv("NO_COLOR") != "" {
		return palette{}
	}
	fi, err := os.Stdout.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return palette{}
	}
	return palette{
		bold:   "\033[1m",
		green:  "\033[0;32m",
		yellow: "\033[0;33m",
		red:    "\033[0;31m",
		cyan:   "\033[0;36m",
		dim:    "\033[2m",
		reset:  "\033[0m",
	}
}

var skipDirNames = map[string]bool{
	".cache":       true,
	".gradle":      true,
	".local":       true,
	".mozilla":     true,
	".npm":         true,
	".ollama":      true,
	".var":         true,
	"Android":      true,
	"Downloads":    true,
	"Music":        true,
	"Pictures":     true,
	"Videos":       true,
	"__pycache__":  true,
	"build":        true,
	"go":           true,
	"node_modules": true,
	"snap":         true,
	"target":       true,
}

type config struct {
	root       string
	dryRun     bool
	yes        bool
	skipSys    bool
	skipGit    bool
	skipTools  bool
	skipGoMod  bool
	includeFW  bool
	githubOnly bool
	allowDirty bool
	maxDepth   int
}

func main() {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error resolving home dir: %v\n", err)
		os.Exit(1)
	}

	var cfg config
	flag.StringVar(&cfg.root, "root", home, "root directory to scan for git repositories")
	flag.BoolVar(&cfg.dryRun, "n", false, "dry-run: show what would be updated without making changes")
	flag.BoolVar(&cfg.dryRun, "dry-run", false, "dry-run: show what would be updated without making changes")
	flag.BoolVar(&cfg.yes, "y", false, "pass -y to apt upgrade and flatpak update")
	flag.BoolVar(&cfg.skipSys, "skip-sys", false, "skip apt, flatpak, and snap updates")
	flag.BoolVar(&cfg.skipGit, "skip-git", false, "skip pulling git repositories")
	flag.BoolVar(&cfg.skipTools, "skip-tools", false, "skip gcloud and nvim plugin updates")
	flag.BoolVar(&cfg.skipGoMod, "skip-gomod", false, "skip checking go.mod files for stale Go versions")
	flag.BoolVar(&cfg.includeFW, "fw", false, "include fwupdmgr firmware updates")
	flag.BoolVar(&cfg.githubOnly, "github-only", false, "only pull repositories with a github.com remote")
	flag.BoolVar(&cfg.allowDirty, "allow-dirty", false, "attempt git pull --ff-only even if working tree has uncommitted changes")
	flag.IntVar(&cfg.maxDepth, "max-depth", 4, "maximum directory depth under -root to search for .git")
	flag.Parse()

	if !cfg.skipSys {
		if err := runSystemUpdates(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "system update failed: %v\n", err)
			os.Exit(1)
		}
	}

	if !cfg.skipTools {
		if err := runToolUpdates(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "tool update failed: %v\n", err)
			os.Exit(1)
		}
	}

	if !cfg.skipGit {
		if err := runGitUpdates(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "git sync finished with errors: %v\n", err)
			os.Exit(1)
		}
	}
}

func runSystemUpdates(cfg config) error {
	type sysStep struct {
		bin           string
		args          []string
		okExitCodeTwo bool
	}
	steps := []sysStep{
		{"apt", []string{"apt", "update"}, false},
		{"apt", aptUpgradeArgs(cfg.yes), false},
		{"flatpak", flatpakArgs(cfg.yes), false},
		{"snap", []string{"snap", "refresh"}, false},
	}
	if cfg.includeFW {
		steps = append(steps,
			sysStep{"fwupdmgr", []string{"fwupdmgr", "refresh"}, true},
			sysStep{"fwupdmgr", fwupdmgrUpdateArgs(cfg.yes), true},
		)
	}

	var active []sysStep
	for _, s := range steps {
		if _, err := exec.LookPath(s.bin); err != nil {
			continue
		}
		active = append(active, s)
	}
	if len(active) == 0 {
		return nil
	}

	c := newPalette()
	fmt.Printf("%s=== System & Firmware Updates ===%s\n", c.bold+c.cyan, c.reset)
	if cfg.dryRun {
		for _, s := range active {
			fmt.Printf("  %s[dry-run]%s sudo %s\n", c.cyan, c.reset, strings.Join(s.args, " "))
		}
		return nil
	}

	// Prompt once upfront for sudo credentials.
	sudoCheck := exec.Command("sudo", "-v")
	sudoCheck.Stdin = os.Stdin
	sudoCheck.Stdout = os.Stdout
	sudoCheck.Stderr = os.Stderr
	if err := sudoCheck.Run(); err != nil {
		return fmt.Errorf("sudo authentication failed: %w", err)
	}

	for _, s := range active {
		fmt.Printf("\n%s--> sudo %s%s\n", c.bold+c.cyan, strings.Join(s.args, " "), c.reset)
		cmd := exec.Command("sudo", s.args...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			if exitErr, ok := err.(*exec.ExitError); ok && s.okExitCodeTwo && exitErr.ExitCode() == 2 {
				continue
			}
			return fmt.Errorf("sudo %s: %w", strings.Join(s.args, " "), err)
		}
	}
	return nil
}

func runToolUpdates(cfg config) error {
	type toolStep struct {
		bin  string
		args []string
	}
	var candidates []toolStep
	if cfg.yes {
		candidates = append(candidates, toolStep{"gcloud", []string{"components", "update", "--quiet"}})
	} else {
		candidates = append(candidates, toolStep{"gcloud", []string{"components", "update"}})
	}
	candidates = append(candidates, toolStep{"nvim", []string{"--headless", "+Lazy! sync", "+qa"}})

	var active []toolStep
	for _, s := range candidates {
		if _, err := exec.LookPath(s.bin); err != nil {
			continue
		}
		active = append(active, s)
	}
	if len(active) == 0 {
		return nil
	}

	c := newPalette()
	fmt.Printf("\n%s=== Tool & Editor Updates ===%s\n", c.bold+c.cyan, c.reset)
	for _, s := range active {
		if cfg.dryRun {
			fmt.Printf("  %s[dry-run]%s %s %s\n", c.cyan, c.reset, s.bin, strings.Join(s.args, " "))
			continue
		}
		fmt.Printf("\n%s--> %s %s%s\n", c.bold+c.cyan, s.bin, strings.Join(s.args, " "), c.reset)
		cmd := exec.Command(s.bin, s.args...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s %s: %w", s.bin, strings.Join(s.args, " "), err)
		}
	}
	return nil
}

func fwupdmgrUpdateArgs(yes bool) []string {
	if yes {
		return []string{"fwupdmgr", "update", "-y"}
	}
	return []string{"fwupdmgr", "update"}
}

func aptUpgradeArgs(yes bool) []string {
	if yes {
		return []string{"apt", "upgrade", "-y"}
	}
	return []string{"apt", "upgrade"}
}

func flatpakArgs(yes bool) []string {
	if yes {
		return []string{"flatpak", "update", "-y"}
	}
	return []string{"flatpak", "update"}
}

// findGitRepos walks root up to maxDepth and returns sorted repo directories containing .git.
func findGitRepos(root string, maxDepth int) ([]string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	var repos []string

	err = filepath.WalkDir(absRoot, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil // skip unreadable directories without aborting scan
		}
		if !d.IsDir() {
			return nil
		}
		if path == absRoot {
			return nil
		}

		rel, err := filepath.Rel(absRoot, path)
		if err != nil {
			return nil
		}
		depth := len(strings.Split(rel, string(filepath.Separator)))
		name := d.Name()

		if name == ".git" {
			repos = append(repos, filepath.Dir(path))
			return filepath.SkipDir
		}

		// Always skip heavy non-repo directories, but allow ~/AndroidStudioProjects if someone has projects there.
		if skipDirNames[name] {
			return filepath.SkipDir
		}
		if depth >= maxDepth {
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Deduplicate in case a repo has submodules at the same depth and sort cleanly.
	sort.Strings(repos)
	var filtered []string
	for _, r := range repos {
		if len(filtered) > 0 && strings.HasPrefix(r, filtered[len(filtered)-1]+string(filepath.Separator)) {
			continue
		}
		filtered = append(filtered, r)
	}
	return filtered, nil
}

func runGitUpdates(cfg config) error {
	c := newPalette()
	fmt.Printf("\n%s=== Git Repositories under %s ===%s\n", c.bold+c.cyan, cfg.root, c.reset)
	repos, err := findGitRepos(cfg.root, cfg.maxDepth)
	if err != nil {
		return err
	}
	if len(repos) == 0 {
		fmt.Println("No git repositories found.")
		return nil
	}

	var updated, skipped, failed, staleMods int
	var errMsgs []string
	goMajor, goMinor := detectLocalGoVersion()

	printStaleMods := func(repo string) {
		if cfg.skipGoMod || goMajor == 0 || !isOwnRepo(repo) {
			return
		}
		warnings := checkRepoGoMods(repo, goMajor, goMinor)
		for _, w := range warnings {
			fmt.Printf("    %s[stale]%s   %s\n", c.yellow, c.reset, w)
			staleMods++
		}
	}

	for _, repo := range repos {
		if cfg.githubOnly && !hasGitHubRemote(repo) {
			continue
		}
		upstream, ok := gitUpstream(repo)
		if !ok {
			fmt.Printf("  %s[skip]%s    %-42s %s(no upstream branch)%s\n", c.yellow, c.reset, shortenHome(repo, cfg.root), c.dim, c.reset)
			skipped++
			printStaleMods(repo)
			continue
		}
		dirty, err := gitIsDirty(repo)
		if err != nil {
			fmt.Printf("  %s[fail]%s    %-42s %s(%v)%s\n", c.red, c.reset, shortenHome(repo, cfg.root), c.red, err, c.reset)
			failed++
			errMsgs = append(errMsgs, fmt.Sprintf("%s: %v", repo, err))
			continue
		}
		if dirty && !cfg.allowDirty {
			fmt.Printf("  %s[skip]%s    %-42s %s(uncommitted changes)%s\n", c.yellow, c.reset, shortenHome(repo, cfg.root), c.dim, c.reset)
			skipped++
			printStaleMods(repo)
			continue
		}

		if cfg.dryRun {
			fmt.Printf("  %s[dry-run]%s %-42s %s(git pull --ff-only from %s)%s\n", c.cyan, c.reset, shortenHome(repo, cfg.root), c.dim, upstream, c.reset)
			printStaleMods(repo)
			continue
		}

		out, err := gitPullFFOnly(repo)
		if err != nil {
			fmt.Printf("  %s[fail]%s    %-42s %s(%v)%s\n", c.red, c.reset, shortenHome(repo, cfg.root), c.red, err, c.reset)
			failed++
			errMsgs = append(errMsgs, fmt.Sprintf("%s: %v", repo, err))
			printStaleMods(repo)
			continue
		}
		summary := summarizePullOutput(out)
		fmt.Printf("  %s[ok]%s      %-42s %s(%s)%s\n", c.green, c.reset, shortenHome(repo, cfg.root), c.dim, summary, c.reset)
		updated++
		printStaleMods(repo)
	}

	staleSuffix := ""
	if staleMods > 0 {
		staleSuffix = fmt.Sprintf(", %s%d stale go.mod%s", c.yellow, staleMods, c.reset)
	}
	fmt.Printf("\n%sGit summary:%s %s%d ok%s, %s%d skipped%s, %s%d failed%s%s\n",
		c.bold, c.reset, c.green, updated, c.reset, c.yellow, skipped, c.reset, c.red, failed, c.reset, staleSuffix)
	if len(errMsgs) > 0 {
		return fmt.Errorf("%d repo(s) failed:\n  %s", len(errMsgs), strings.Join(errMsgs, "\n  "))
	}
	return nil
}

func hasGitHubRemote(repo string) bool {
	out, err := exec.Command("git", "-C", repo, "remote", "-v").Output()
	if err != nil {
		return false
	}
	return strings.Contains(strings.ToLower(string(out)), "github.com")
}

func gitUpstream(repo string) (string, bool) {
	out, err := exec.Command("git", "-C", repo, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}").Output()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

func gitIsDirty(repo string) (bool, error) {
	out, err := exec.Command("git", "-C", repo, "status", "--porcelain").Output()
	if err != nil {
		return false, err
	}
	return len(bytes.TrimSpace(out)) > 0, nil
}

func gitPullFFOnly(repo string) (string, error) {
	cmd := exec.Command("git", "-C", repo, "pull", "--ff-only")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func summarizePullOutput(out string) string {
	trimmed := strings.TrimSpace(out)
	if strings.Contains(trimmed, "Already up to date.") {
		return "up to date"
	}
	lines := strings.Split(trimmed, "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func shortenHome(path, root string) string {
	if path == root {
		return "~"
	}
	prefix := strings.TrimRight(root, "/") + "/"
	if strings.HasPrefix(path, prefix) {
		return "~/" + strings.TrimPrefix(path, prefix)
	}
	return path
}

var (
	goVersionRx     = regexp.MustCompile(`go(\d+)\.(\d+)`)
	goModLineRx     = regexp.MustCompile(`(?m)^go\s+((\d+)\.(\d+)(?:\.\d+)?)\s*$`)
	toolchainLineRx = regexp.MustCompile(`(?m)^toolchain\s+go((\d+)\.(\d+)(?:\.\d+)?)\s*$`)
	appEngineGoRx   = regexp.MustCompile(`(?m)^\s*runtime:\s*go1(\d+)\s*$`)
)

func parseGoVersionString(s string) (major, minor int, ok bool) {
	m := goVersionRx.FindStringSubmatch(s)
	if len(m) != 3 {
		return 0, 0, false
	}
	maj, err1 := strconv.Atoi(m[1])
	min, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return maj, min, true
}

func detectLocalGoVersion() (major, minor int) {
	if out, err := exec.Command("go", "env", "GOVERSION").Output(); err == nil {
		if maj, min, ok := parseGoVersionString(strings.TrimSpace(string(out))); ok {
			return maj, min
		}
	}
	if maj, min, ok := parseGoVersionString(runtime.Version()); ok {
		return maj, min
	}
	return 0, 0
}

// isOwnRepo returns true for local-only repos (no remotes) or repos whose remote mentions scottkirkwood or forusers.
func isOwnRepo(repo string) bool {
	out, err := exec.Command("git", "-C", repo, "remote", "-v").Output()
	if err != nil {
		return false
	}
	trimmed := strings.ToLower(strings.TrimSpace(string(out)))
	if trimmed == "" {
		return true
	}
	return strings.Contains(trimmed, "scottkirkwood") || strings.Contains(trimmed, "forusers")
}

// checkRepoGoMods inspects go.mod files within a repository (up to depth 3) and reports stale versions or untidy indirect-only requires.
func checkRepoGoMods(repo string, localMajor, localMinor int) []string {
	appEngineMinor := 0
	if appYAML, err := os.ReadFile(filepath.Join(repo, "app.yaml")); err == nil {
		if m := appEngineGoRx.FindSubmatch(appYAML); len(m) == 2 {
			if v, err := strconv.Atoi(string(m[1])); err == nil {
				appEngineMinor = v
			}
		}
	}

	var modFiles []string
	_ = filepath.WalkDir(repo, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if path == repo {
				return nil
			}
			name := d.Name()
			if name == ".git" || name == "vendor" || skipDirNames[name] {
				return filepath.SkipDir
			}
			rel, err := filepath.Rel(repo, path)
			if err != nil || len(strings.Split(rel, string(filepath.Separator))) > 3 {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == "go.mod" {
			modFiles = append(modFiles, path)
		}
		return nil
	})
	sort.Strings(modFiles)

	var warnings []string
	minSupportedMinor := localMinor - 1
	if minSupportedMinor < 0 {
		minSupportedMinor = 0
	}

	if appEngineMinor > 0 && localMajor == 1 && appEngineMinor < minSupportedMinor {
		warnings = append(warnings, fmt.Sprintf("app.yaml: runtime go1%d is behind supported Go >= 1.%d", appEngineMinor, minSupportedMinor))
	}

	for _, modPath := range modFiles {
		data, err := os.ReadFile(modPath)
		if err != nil {
			continue
		}
		relMod, err := filepath.Rel(repo, modPath)
		if err != nil {
			relMod = "go.mod"
		}
		content := string(data)

		m := goModLineRx.FindStringSubmatch(content)
		if len(m) != 4 {
			warnings = append(warnings, fmt.Sprintf("%s: missing 'go' version directive", relMod))
			continue
		}
		verStr := m[1]
		modMaj, _ := strconv.Atoi(m[2])
		modMin, _ := strconv.Atoi(m[3])

		if appEngineMinor > 0 && modMaj == 1 {
			if modMin > appEngineMinor {
				warnings = append(warnings, fmt.Sprintf("%s: go %s exceeds app.yaml runtime go1%d", relMod, verStr, appEngineMinor))
			} else if modMin < appEngineMinor {
				warnings = append(warnings, fmt.Sprintf("%s: go %s is behind app.yaml runtime go1%d", relMod, verStr, appEngineMinor))
			}
		} else if modMaj < localMajor || (modMaj == localMajor && modMin < minSupportedMinor) {
			warnings = append(warnings, fmt.Sprintf("%s: go %s is stale (local go%d.%d; update to >= %d.%d)", relMod, verStr, localMajor, localMinor, localMajor, minSupportedMinor))
		}

		if tm := toolchainLineRx.FindStringSubmatch(content); len(tm) == 4 {
			tcStr := tm[1]
			tcMaj, _ := strconv.Atoi(tm[2])
			tcMin, _ := strconv.Atoi(tm[3])
			if tcMaj < localMajor || (tcMaj == localMajor && tcMin < minSupportedMinor) {
				warnings = append(warnings, fmt.Sprintf("%s: stale toolchain go%s (local go%d.%d)", relMod, tcStr, localMajor, localMinor))
			}
		}

		if hasOnlyIndirectRequires(content) {
			warnings = append(warnings, fmt.Sprintf("%s: all required modules are '// indirect' (run 'go mod tidy')", relMod))
		}
	}
	return warnings
}

func hasOnlyIndirectRequires(modContent string) bool {
	inBlock := false
	totalReq := 0
	directReq := 0
	for _, rawLine := range strings.Split(modContent, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		if strings.HasPrefix(line, "require (") || line == "require(" {
			inBlock = true
			continue
		}
		if inBlock {
			if line == ")" {
				inBlock = false
				continue
			}
			totalReq++
			if !strings.Contains(line, "// indirect") {
				directReq++
			}
			continue
		}
		if strings.HasPrefix(line, "require ") {
			totalReq++
			if !strings.Contains(line, "// indirect") {
				directReq++
			}
		}
	}
	return totalReq > 0 && directReq == 0
}
