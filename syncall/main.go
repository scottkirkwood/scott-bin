package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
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

	var updated, skipped, failed int
	var errMsgs []string

	for _, repo := range repos {
		if cfg.githubOnly && !hasGitHubRemote(repo) {
			continue
		}
		upstream, ok := gitUpstream(repo)
		if !ok {
			fmt.Printf("  %s[skip]%s    %-42s %s(no upstream branch)%s\n", c.yellow, c.reset, shortenHome(repo, cfg.root), c.dim, c.reset)
			skipped++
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
			continue
		}

		if cfg.dryRun {
			fmt.Printf("  %s[dry-run]%s %-42s %s(git pull --ff-only from %s)%s\n", c.cyan, c.reset, shortenHome(repo, cfg.root), c.dim, upstream, c.reset)
			continue
		}

		out, err := gitPullFFOnly(repo)
		if err != nil {
			fmt.Printf("  %s[fail]%s    %-42s %s(%v)%s\n", c.red, c.reset, shortenHome(repo, cfg.root), c.red, err, c.reset)
			failed++
			errMsgs = append(errMsgs, fmt.Sprintf("%s: %v", repo, err))
			continue
		}
		summary := summarizePullOutput(out)
		fmt.Printf("  %s[ok]%s      %-42s %s(%s)%s\n", c.green, c.reset, shortenHome(repo, cfg.root), c.dim, summary, c.reset)
		updated++
	}

	fmt.Printf("\n%sGit summary:%s %s%d ok%s, %s%d skipped%s, %s%d failed%s\n",
		c.bold, c.reset, c.green, updated, c.reset, c.yellow, skipped, c.reset, c.red, failed, c.reset)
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
