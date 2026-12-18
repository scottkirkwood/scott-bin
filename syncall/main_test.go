package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestFindGitRepos(t *testing.T) {
	root := t.TempDir()

	// Real repos at varying depths
	zk := filepath.Join(root, "zk")
	forusers := filepath.Join(root, "20p", "forusers.com")
	submod := filepath.Join(root, "20p", "forusers.com", "vendor", "sub")
	ignoredCache := filepath.Join(root, ".cache", "some-repo")

	for _, d := range []string{zk, forusers, submod, ignoredCache} {
		if err := os.MkdirAll(filepath.Join(d, ".git"), 0755); err != nil {
			t.Fatal(err)
		}
	}

	got, err := findGitRepos(root, 4)
	if err != nil {
		t.Fatalf("findGitRepos failed: %v", err)
	}
	want := []string{forusers, zk}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("findGitRepos() = %v, want %v", got, want)
	}
}

func TestSummarizePullOutput(t *testing.T) {
	if got := summarizePullOutput("Already up to date.\n"); got != "up to date" {
		t.Errorf("got %q, want up to date", got)
	}
	if got := summarizePullOutput("Updating abc..def\nFast-forward\n 2 files changed\n"); got != "2 files changed" {
		t.Errorf("got %q, want '2 files changed'", got)
	}
}

func TestShortenHome(t *testing.T) {
	if got := shortenHome("/home/scott/zk", "/home/scott"); got != "~/zk" {
		t.Errorf("got %q, want ~/zk", got)
	}
	if got := shortenHome("/home/scott", "/home/scott"); got != "~" {
		t.Errorf("got %q, want ~", got)
	}
}

func TestParseGoVersionString(t *testing.T) {
	maj, min, ok := parseGoVersionString("go1.27.5")
	if !ok || maj != 1 || min != 27 {
		t.Fatalf("parseGoVersionString(go1.27.5) = (%d, %d, %v), want (1, 27, true)", maj, min, ok)
	}
}

func TestCheckRepoGoMods(t *testing.T) {
	// 1. Up-to-date module (1.26 when local is 1.27) -> no warnings
	freshRepo := t.TempDir()
	if err := os.WriteFile(filepath.Join(freshRepo, "go.mod"), []byte("module example.com/fresh\n\ngo 1.26.0\n\nrequire golang.org/x/text v0.45.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if warnings := checkRepoGoMods(freshRepo, 1, 27); len(warnings) != 0 {
		t.Errorf("expected 0 warnings for fresh repo, got %v", warnings)
	}

	// 2. Stale go version + stale toolchain + indirect-only submodule + ignored vendor
	staleRepo := t.TempDir()
	rootMod := "module example.com/stale\n\ngo 1.18\n\ntoolchain go1.24.4\n"
	if err := os.WriteFile(filepath.Join(staleRepo, "go.mod"), []byte(rootMod), 0644); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(staleRepo, "omron")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatal(err)
	}
	subMod := "module omron\n\ngo 1.26\n\nrequire (\n\tgithub.com/godbus/dbus/v5 v5.2.4 // indirect\n)\n"
	if err := os.WriteFile(filepath.Join(subDir, "go.mod"), []byte(subMod), 0644); err != nil {
		t.Fatal(err)
	}
	vendorDir := filepath.Join(staleRepo, "vendor", "old")
	if err := os.MkdirAll(vendorDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vendorDir, "go.mod"), []byte("module old\n\ngo 1.11\n"), 0644); err != nil {
		t.Fatal(err)
	}

	warnings := checkRepoGoMods(staleRepo, 1, 27)
	if len(warnings) != 3 {
		t.Fatalf("expected 3 warnings (stale go, stale toolchain, indirect-only), got %d: %v", len(warnings), warnings)
	}

	// 3. App Engine app.yaml runtime check
	gaeRepo := t.TempDir()
	if err := os.WriteFile(filepath.Join(gaeRepo, "app.yaml"), []byte("runtime: go126\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gaeRepo, "go.mod"), []byte("module gae\n\ngo 1.27.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gaeWarnings := checkRepoGoMods(gaeRepo, 1, 27)
	if len(gaeWarnings) != 1 {
		t.Fatalf("expected 1 warning when go.mod exceeds app.yaml runtime, got %v", gaeWarnings)
	}
}
