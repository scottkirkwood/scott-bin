package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultSrc = "/media/scott/19edef4f-3a85-4af0-b420-00fc5748b671/download/images/corel"
)

type batchJob struct {
	outDir string
	files  []string
}

type convertResult struct {
	converted atomic.Int64
	skipped   atomic.Int64
	failed    atomic.Int64
	mu        sync.Mutex
	failures  []string
}

func (r *convertResult) addFailure(path string, err error) {
	r.failed.Add(1)
	r.mu.Lock()
	r.failures = append(r.failures, fmt.Sprintf("%s: %v", path, err))
	r.mu.Unlock()
}

// DestPathForCMX maps <srcRoot>/<rel>/<name>.cmx -> <dstRoot>/<rel>/<name>.svg.
func DestPathForCMX(srcRoot, dstRoot, cmxPath string) (string, error) {
	rel, err := filepath.Rel(srcRoot, cmxPath)
	if err != nil {
		return "", fmt.Errorf("relative path for %s: %w", cmxPath, err)
	}
	ext := filepath.Ext(rel)
	if !strings.EqualFold(ext, ".cmx") {
		return "", fmt.Errorf("not a .cmx file: %s", cmxPath)
	}
	base := strings.TrimSuffix(rel, ext)
	return filepath.Join(dstRoot, base+".svg"), nil
}

// ValidateSVG parses data as XML and ensures it is non-empty, well-formed, and rooted at <svg>.
func ValidateSVG(data []byte) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return errors.New("empty SVG file")
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	sawRoot := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid XML: %w", err)
		}
		if se, ok := tok.(xml.StartElement); ok && !sawRoot {
			sawRoot = true
			if !strings.EqualFold(se.Name.Local, "svg") {
				return fmt.Errorf("unexpected root element <%s>, want <svg>", se.Name.Local)
			}
		}
	}
	if !sawRoot {
		return errors.New("no root <svg> element found")
	}
	return nil
}

// ValidateSVGFile reads and validates an SVG file on disk.
func ValidateSVGFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return ValidateSVG(data)
}

// ChunkStrings splits items into slices of at most size elements.
func ChunkStrings(items []string, size int) [][]string {
	if size <= 0 {
		size = 1
	}
	var chunks [][]string
	for i := 0; i < len(items); i += size {
		end := i + size
		if end > len(items) {
			end = len(items)
		}
		chunks = append(chunks, items[i:end])
	}
	return chunks
}

func runLibreOfficeBatch(profileDir, outDir string, files []string) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", outDir, err)
	}
	args := make([]string, 0, 5+len(files))
	args = append(args,
		"--headless",
		"--norestore",
		"--invisible",
		fmt.Sprintf("-env:UserInstallation=file://%s", profileDir),
		"--convert-to", "svg",
		"--outdir", outDir,
	)
	args = append(args, files...)

	cmd := exec.Command("libreoffice", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("libreoffice failed (%w): %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func processJob(srcRoot, dstRoot, profileDir string, job batchJob, res *convertResult) {
	if len(job.files) == 0 {
		return
	}
	if err := runLibreOfficeBatch(profileDir, job.outDir, job.files); err != nil {
		// If a multi-file batch failed, retry each file individually so one bad .cmx
		// does not prevent the rest of the batch from converting, while still reporting the bad file.
		if len(job.files) > 1 {
			for _, f := range job.files {
				processJob(srcRoot, dstRoot, profileDir, batchJob{outDir: job.outDir, files: []string{f}}, res)
			}
			return
		}
		res.addFailure(job.files[0], err)
		return
	}

	for _, srcFile := range job.files {
		dstFile, err := DestPathForCMX(srcRoot, dstRoot, srcFile)
		if err != nil {
			res.addFailure(srcFile, err)
			continue
		}
		if err := ValidateSVGFile(dstFile); err != nil {
			res.addFailure(dstFile, err)
			continue
		}
		res.converted.Add(1)
	}
}

func collectJobs(srcRoot, dstRoot string, batchSize int, force bool, res *convertResult) ([]batchJob, error) {
	byDir := make(map[string][]string)

	err := filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("walk %s: %w", path, walkErr)
		}
		if d.IsDir() {
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".cmx") {
			return nil
		}
		dstFile, err := DestPathForCMX(srcRoot, dstRoot, path)
		if err != nil {
			return err
		}
		if !force {
			if err := ValidateSVGFile(dstFile); err == nil {
				res.skipped.Add(1)
				return nil
			}
		}
		outDir := filepath.Dir(dstFile)
		byDir[outDir] = append(byDir[outDir], path)
		return nil
	})
	if err != nil {
		return nil, err
	}

	dirs := make([]string, 0, len(byDir))
	for d := range byDir {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)

	var jobs []batchJob
	for _, outDir := range dirs {
		files := byDir[outDir]
		sort.Strings(files)
		for _, chunk := range ChunkStrings(files, batchSize) {
			jobs = append(jobs, batchJob{outDir: outDir, files: chunk})
		}
	}
	return jobs, nil
}

func verifyAllSVGs(dstRoot string, workers int) (total int64, invalid []string, err error) {
	var paths []string
	walkErr := filepath.WalkDir(dstRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.EqualFold(filepath.Ext(d.Name()), ".svg") {
			paths = append(paths, path)
		}
		return nil
	})
	if walkErr != nil {
		return 0, nil, walkErr
	}

	ch := make(chan string, 256)
	var mu sync.Mutex
	var okCount atomic.Int64
	var wg sync.WaitGroup

	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range ch {
				if vErr := ValidateSVGFile(p); vErr != nil {
					mu.Lock()
					invalid = append(invalid, fmt.Sprintf("%s: %v", p, vErr))
					mu.Unlock()
				} else {
					okCount.Add(1)
				}
			}
		}()
	}

	for _, p := range paths {
		ch <- p
	}
	close(ch)
	wg.Wait()

	return okCount.Load(), invalid, nil
}

func defaultDst() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "Corel"
	}
	return filepath.Join(home, "Pictures", "Corel")
}

func main() {
	srcRoot := flag.String("src", defaultSrc, "Source root containing .cmx files")
	dstRoot := flag.String("dst", defaultDst(), "Destination root for .svg files")
	workers := flag.Int("workers", runtime.NumCPU(), "Number of parallel LibreOffice workers")
	batchSize := flag.Int("batch", 80, "Number of .cmx files per LibreOffice invocation")
	force := flag.Bool("force", false, "Reconvert even if destination .svg already exists and parses")
	verifyOnly := flag.Bool("verify-only", false, "Only validate all .svg files in -dst without converting")
	flag.Parse()

	if *workers < 1 {
		*workers = 1
	}

	if *verifyOnly {
		okCount, invalid, err := verifyAllSVGs(*dstRoot, *workers)
		if err != nil {
			fmt.Fprintf(os.Stderr, "verify failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Verified %d valid SVGs, %d invalid\n", okCount, len(invalid))
		for _, msg := range invalid {
			fmt.Fprintln(os.Stderr, "INVALID:", msg)
		}
		if len(invalid) > 0 {
			os.Exit(1)
		}
		return
	}

	start := time.Now()
	fmt.Printf("Scanning %s -> %s (workers=%d, batch=%d, force=%v)\n", *srcRoot, *dstRoot, *workers, *batchSize, *force)

	var res convertResult
	jobs, err := collectJobs(*srcRoot, *dstRoot, *batchSize, *force, &res)
	if err != nil {
		fmt.Fprintf(os.Stderr, "scan failed: %v\n", err)
		os.Exit(1)
	}

	var toConvert int64
	for _, j := range jobs {
		toConvert += int64(len(j.files))
	}
	fmt.Printf("Found %d already-valid skipped, %d to convert across %d batches\n",
		res.skipped.Load(), toConvert, len(jobs))

	if len(jobs) > 0 {
		tmpProfiles, err := os.MkdirTemp("", "corel-copy-lo-*")
		if err != nil {
			fmt.Fprintf(os.Stderr, "create temp dir: %v\n", err)
			os.Exit(1)
		}
		defer os.RemoveAll(tmpProfiles)

		jobCh := make(chan batchJob, len(jobs))
		for _, j := range jobs {
			jobCh <- j
		}
		close(jobCh)

		stopProgress := make(chan struct{})
		go func() {
			ticker := time.NewTicker(10 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					done := res.converted.Load() + res.failed.Load()
					elapsed := time.Since(start).Seconds()
					rate := float64(done) / elapsed
					fmt.Printf("[%.0fs] converted=%d/%d failed=%d (%.1f files/s)\n",
						elapsed, res.converted.Load(), toConvert, res.failed.Load(), rate)
				case <-stopProgress:
					return
				}
			}
		}()

		var wg sync.WaitGroup
		for w := range *workers {
			wg.Add(1)
			profileDir := filepath.Join(tmpProfiles, fmt.Sprintf("worker-%d", w))
			go func() {
				defer wg.Done()
				for job := range jobCh {
					processJob(*srcRoot, *dstRoot, profileDir, job, &res)
				}
			}()
		}
		wg.Wait()
		close(stopProgress)
	}

	fmt.Printf("Done in %s: converted=%d skipped=%d failed=%d\n",
		time.Since(start).Round(time.Second), res.converted.Load(), res.skipped.Load(), res.failed.Load())
	if len(res.failures) > 0 {
		for _, f := range res.failures {
			fmt.Fprintln(os.Stderr, "FAILURE:", f)
		}
		os.Exit(1)
	}
}
