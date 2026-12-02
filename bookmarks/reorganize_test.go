package main

import (
	"strings"
	"testing"
)

func TestReorganizePromotesMeAndMergesDuplicates(t *testing.T) {
	input := `<!DOCTYPE NETSCAPE-Bookmark-file-1>
<DL><p>
    <DT><H3 PERSONAL_TOOLBAR_FOLDER="true">Bookmarks bar</H3>
    <DL><p>
        <DT><H3>Me</H3>
        <DL><p>
            <DT><H3>Development</H3>
            <DL><p>
                <DT><H3>webdev</H3>
                <DL><p>
                    <DT><A HREF="https://a.com">A</A>
                </DL><p>
                <DT><H3>webdev</H3>
                <DL><p>
                    <DT><A HREF="https://b.com">B</A>
                </DL><p>
            </DL><p>
            <DT><H3>games</H3>
            <DL><p>
                <DT><A HREF="https://g1.com">G1</A>
            </DL><p>
        </DL><p>
        <DT><H3>Games</H3>
        <DL><p>
            <DT><A HREF="https://g2.com">G2</A>
        </DL><p>
        <DT><H3>Development</H3>
        <DL><p>
            <DT><A HREF="https://dev.com">Dev</A>
        </DL><p>
    </DL><p>
</DL><p>
`
	doc, err := ParseBookmarks(strings.NewReader(input))
	if err != nil {
		t.Fatalf("ParseBookmarks failed: %v", err)
	}

	Reorganize(doc, DefaultReorganizeOptions())

	var paths []string
	doc.Walk(func(path []string, n *Node) {
		if !n.IsFolder {
			paths = append(paths, strings.Join(path, "/")+" -> "+n.Title)
		}
	})

	want := map[string]bool{
		"Bookmarks bar/Development/Webdev -> A": true,
		"Bookmarks bar/Development/Webdev -> B": true,
		"Bookmarks bar/Development -> Dev":      true,
		"Bookmarks bar/Games -> G1":             true,
		"Bookmarks bar/Games -> G2":             true,
	}
	if len(paths) != len(want) {
		t.Fatalf("expected %d bookmarks, got %d: %v", len(want), len(paths), paths)
	}
	for _, p := range paths {
		if !want[p] {
			t.Errorf("unexpected bookmark path: %q", p)
		}
	}
}
