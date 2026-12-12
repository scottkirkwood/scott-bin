package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestDestPathForCMX(t *testing.T) {
	src := "/media/drive/corel"
	dst := "/home/scott/Pictures/Corel"

	got, err := DestPathForCMX(src, dst, "/media/drive/corel/clipart/trees/treec003.cmx")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := "/home/scott/Pictures/Corel/clipart/trees/treec003.svg"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	gotUpper, err := DestPathForCMX(src, dst, "/media/drive/corel/clipart/SAMPLE.CMX")
	if err != nil {
		t.Fatalf("unexpected error for uppercase: %v", err)
	}
	wantUpper := "/home/scott/Pictures/Corel/clipart/SAMPLE.svg"
	if gotUpper != wantUpper {
		t.Fatalf("got %q, want %q", gotUpper, wantUpper)
	}

	if _, err := DestPathForCMX(src, dst, "/media/drive/corel/clipart/a.cmx.svg"); err == nil {
		t.Fatal("expected error for non-.cmx extension")
	}
}

func TestValidateSVG(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{
			name:    "valid svg",
			input:   `<?xml version="1.0" encoding="UTF-8"?><svg xmlns="http://www.w3.org/2000/svg"><g><path d="M0 0"/></g></svg>`,
			wantErr: false,
		},
		{
			name:    "empty",
			input:   "   \n\t ",
			wantErr: true,
		},
		{
			name:    "wrong root element",
			input:   `<html><body>hello</body></html>`,
			wantErr: true,
		},
		{
			name:    "malformed xml",
			input:   `<svg><g></svg>`,
			wantErr: true,
		},
		{
			name:    "truncated xml",
			input:   `<svg><g><path d="M0 0"/>`,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateSVG([]byte(tc.input))
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateSVG() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestChunkStrings(t *testing.T) {
	chunks := ChunkStrings([]string{"a", "b", "c", "d", "e"}, 2)
	if len(chunks) != 3 || len(chunks[0]) != 2 || len(chunks[2]) != 1 {
		t.Fatalf("unexpected chunks: %+v", chunks)
	}
}

func TestLibreOfficeRealCMXConversion(t *testing.T) {
	sample := "/media/scott/19edef4f-3a85-4af0-b420-00fc5748b671/download/images/corel/clipart/trees/treec003.cmx"
	if _, err := os.Stat(sample); err != nil {
		t.Skipf("sample .cmx not available: %v", err)
	}
	if _, err := exec.LookPath("libreoffice"); err != nil {
		t.Skip("libreoffice not installed")
	}

	tmpDir := t.TempDir()
	profileDir := filepath.Join(tmpDir, "lo-profile")
	outDir := filepath.Join(tmpDir, "out")

	if err := runLibreOfficeBatch(profileDir, outDir, []string{sample}); err != nil {
		t.Fatalf("runLibreOfficeBatch failed: %v", err)
	}

	outSVG := filepath.Join(outDir, "treec003.svg")
	if err := ValidateSVGFile(outSVG); err != nil {
		t.Fatalf("generated SVG failed validation: %v", err)
	}
}
