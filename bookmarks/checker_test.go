package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCheckerStatusClassification(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.WriteHeader(http.StatusOK)
		case "/head-rejected":
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.WriteHeader(http.StatusOK)
		case "/redirect-target":
			w.WriteHeader(http.StatusOK)
		case "/redirect":
			http.Redirect(w, r, "/redirect-target", http.StatusMovedPermanently)
		case "/forbidden":
			w.WriteHeader(http.StatusForbidden)
		case "/notfound":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	htmlInput := `<!DOCTYPE NETSCAPE-Bookmark-file-1>
<DL><p>
    <DT><H3>Test</H3>
    <DL><p>
        <DT><A HREF="` + srv.URL + `/ok">OK</A>
        <DT><A HREF="` + srv.URL + `/head-rejected">Head Rejected</A>
        <DT><A HREF="` + srv.URL + `/redirect">Redirect</A>
        <DT><A HREF="` + srv.URL + `/forbidden">Forbidden</A>
        <DT><A HREF="` + srv.URL + `/notfound">Not Found</A>
        <DT><A HREF="javascript:void(0)">Bookmarklet</A>
    </DL><p>
</DL><p>
`
	doc, err := ParseBookmarks(strings.NewReader(htmlInput))
	if err != nil {
		t.Fatalf("ParseBookmarks failed: %v", err)
	}

	checker := NewChecker(4, 3*time.Second)
	results := checker.CheckAll(context.Background(), doc)
	if len(results) != 6 {
		t.Fatalf("expected 6 results, got %d", len(results))
	}

	want := []struct {
		title  string
		status LinkStatus
	}{
		{"OK", StatusOK},
		{"Head Rejected", StatusOK},
		{"Redirect", StatusOK},
		{"Forbidden", StatusBlocked},
		{"Not Found", StatusBroken},
		{"Bookmarklet", StatusSkipped},
	}

	for i, w := range want {
		if results[i].Title != w.title {
			t.Errorf("result[%d].Title = %q, want %q", i, results[i].Title, w.title)
		}
		if results[i].Status != w.status {
			t.Errorf("result[%d] (%s) status = %q, want %q (code=%d err=%s)",
				i, results[i].Title, results[i].Status, w.status, results[i].StatusCode, results[i].Err)
		}
	}
	if results[2].FinalURL != srv.URL+"/redirect-target" {
		t.Errorf("expected redirect FinalURL %q, got %q", srv.URL+"/redirect-target", results[2].FinalURL)
	}
}
