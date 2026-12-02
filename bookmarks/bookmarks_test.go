package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestParseAndWriteRoundTrip(t *testing.T) {
	input := `<!DOCTYPE NETSCAPE-Bookmark-file-1>
<META HTTP-EQUIV="Content-Type" CONTENT="text/html; charset=UTF-8">
<TITLE>Bookmarks</TITLE>
<H1>Bookmarks</H1>
<DL><p>
    <DT><H3 ADD_DATE="1653403353" PERSONAL_TOOLBAR_FOLDER="true">Bookmarks bar</H3>
    <DL><p>
        <DT><A HREF="https://example.com/?a=1&amp;b=2" ADD_DATE="1275933969">Example &amp; Test</A>
        <DT><H3 ADD_DATE="1600009954">Subfolder</H3>
        <DL><p>
            <DT><A HREF="http://foo.bar/">Foo&#39;s Bar</A>
        </DL><p>
    </DL><p>
</DL><p>
`
	doc, err := ParseBookmarks(strings.NewReader(input))
	if err != nil {
		t.Fatalf("ParseBookmarks failed: %v", err)
	}

	folders, bookmarks := doc.Stats()
	if folders != 2 || bookmarks != 2 {
		t.Fatalf("expected 2 folders and 2 bookmarks, got %d folders and %d bookmarks", folders, bookmarks)
	}

	var buf bytes.Buffer
	if err := doc.WriteHTML(&buf); err != nil {
		t.Fatalf("WriteHTML failed: %v", err)
	}

	doc2, err := ParseBookmarks(&buf)
	if err != nil {
		t.Fatalf("re-parse failed: %v", err)
	}

	f2, b2 := doc2.Stats()
	if f2 != 2 || b2 != 2 {
		t.Fatalf("round-trip stats mismatch: got %d folders, %d bookmarks", f2, b2)
	}

	var titles []string
	doc2.Walk(func(path []string, n *Node) {
		if !n.IsFolder {
			titles = append(titles, strings.Join(path, "/")+" -> "+n.Title+" ("+n.URL+")")
		}
	})
	if len(titles) != 2 {
		t.Fatalf("expected 2 bookmarks, got %d", len(titles))
	}
	if titles[0] != "Bookmarks bar -> Example & Test (https://example.com/?a=1&b=2)" {
		t.Errorf("unexpected first bookmark: %q", titles[0])
	}
	if titles[1] != "Bookmarks bar/Subfolder -> Foo's Bar (http://foo.bar/)" {
		t.Errorf("unexpected second bookmark: %q", titles[1])
	}
}

func TestNormalizeURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"HTTPS://Example.COM/", "https://example.com"},
		{"http://example.com/foo/", "http://example.com/foo"},
		{"http://example.com/foo?a=1", "http://example.com/foo?a=1"},
	}
	for _, tc := range cases {
		if got := NormalizeURL(tc.in); got != tc.want {
			t.Errorf("NormalizeURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
