package main

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// LinkStatus represents the result category of checking a bookmark URL.
type LinkStatus string

const (
	StatusOK      LinkStatus = "ok"
	StatusBlocked LinkStatus = "blocked" // 401, 403, 429 — likely bot protection or auth, not necessarily dead
	StatusBroken  LinkStatus = "broken"  // 404, 410, 5xx, DNS failure, connection refused, timeout
	StatusSkipped LinkStatus = "skipped" // non-http(s) scheme
)

// CheckResult holds the outcome of checking a single bookmark.
type CheckResult struct {
	Path       string
	Title      string
	URL        string
	FinalURL   string
	StatusCode int
	Status     LinkStatus
	Err        string
}

// Checker checks HTTP/HTTPS bookmark URLs concurrently.
type Checker struct {
	Client      *http.Client
	Concurrency int
	Timeout     time.Duration
}

// NewChecker creates a Checker with sensible defaults.
func NewChecker(concurrency int, timeout time.Duration) *Checker {
	if concurrency <= 0 {
		concurrency = 16
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	transport := &http.Transport{
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     30 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
	}
	client := &http.Client{
		Timeout:   timeout,
		Transport: transport,
	}
	return &Checker{
		Client:      client,
		Concurrency: concurrency,
		Timeout:     timeout,
	}
}

type checkJob struct {
	index int
	path  string
	node  *Node
}

// CheckAll checks all bookmarks in doc and returns results in document order.
func (c *Checker) CheckAll(ctx context.Context, doc *BookmarkDoc) []CheckResult {
	var jobs []checkJob
	doc.Walk(func(path []string, n *Node) {
		if !n.IsFolder {
			jobs = append(jobs, checkJob{
				index: len(jobs),
				path:  strings.Join(path, "/"),
				node:  n,
			})
		}
	})

	results := make([]CheckResult, len(jobs))
	jobCh := make(chan checkJob, len(jobs))
	for _, j := range jobs {
		jobCh <- j
	}
	close(jobCh)

	var wg sync.WaitGroup
	workers := c.Concurrency
	if workers > len(jobs) && len(jobs) > 0 {
		workers = len(jobs)
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobCh {
				results[j.index] = c.checkOne(ctx, j.path, j.node)
			}
		}()
	}
	wg.Wait()
	return results
}

func (c *Checker) checkOne(ctx context.Context, path string, n *Node) CheckResult {
	res := CheckResult{
		Path:  path,
		Title: n.Title,
		URL:   n.URL,
	}

	parsed, err := url.Parse(strings.TrimSpace(n.URL))
	if err != nil {
		res.Status = StatusBroken
		res.Err = err.Error()
		return res
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		res.Status = StatusSkipped
		return res
	}

	// Try HEAD first; fall back to GET if the server rejects HEAD.
	code, finalURL, err := c.doRequest(ctx, http.MethodHead, n.URL)
	if err == nil && (code == http.StatusMethodNotAllowed || code == http.StatusForbidden || code == http.StatusBadRequest || code == http.StatusNotImplemented) {
		code, finalURL, err = c.doRequest(ctx, http.MethodGet, n.URL)
	} else if err != nil && !errors.Is(err, context.Canceled) {
		// Some servers reset connections on HEAD; try GET once before declaring broken.
		if gCode, gFinal, gErr := c.doRequest(ctx, http.MethodGet, n.URL); gErr == nil {
			code, finalURL, err = gCode, gFinal, nil
		}
	}

	if err != nil {
		res.Status = StatusBroken
		res.Err = err.Error()
		return res
	}

	res.StatusCode = code
	res.FinalURL = finalURL
	switch {
	case code >= 200 && code < 300:
		res.Status = StatusOK
	case code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusTooManyRequests || code == http.StatusServiceUnavailable:
		res.Status = StatusBlocked
	default:
		res.Status = StatusBroken
	}
	return res
}

func (c *Checker) doRequest(ctx context.Context, method, targetURL string) (int, string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, method, targetURL, nil)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")

	resp, err := c.Client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	// Drain a tiny amount so keep-alive connections can be reused without downloading large bodies.
	_, _ = io.CopyN(io.Discard, resp.Body, 4096)

	finalURL := ""
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	return resp.StatusCode, finalURL, nil
}
