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
