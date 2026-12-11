package main

import (
	"testing"
)

func TestParseCDDBQueryAndReadAndDedupe(t *testing.T) {
	queryResp := "210 Found exact matches, list follows (until terminating `.')\r\n" +
		"data 9e0e9180 The Cult / Love\r\n" +
		"data 9f0e9180 The Cult / Love\r\n" +
		"data 9c0e9180 The Cult / Love\r\n" +
		".\r\n"

	hits, err := parseCDDBQuery(queryResp)
	if err != nil {
		t.Fatalf("parseCDDBQuery failed: %v", err)
	}
	if len(hits) != 3 {
		t.Fatalf("got %d hits, want 3", len(hits))
	}

	typoRaw := "210 data 9e0e9180 CD database entry follows\r\n" +
		"DTITLE=The Cult / Love\r\n" +
		"TTITLE0=Nirvana\r\n" +
		"TTITLE1=The Big Neon\r\n" +
		"TTITLE2=Glitter Love\r\n" +
		".\r\n"
	goodRaw := "210 data 9f0e9180 CD database entry follows\r\n" +
		"DTITLE=The Cult / Love\r\n" +
		"DYEAR=1985\r\n" +
		"TTITLE0=Nirvana\r\n" +
		"TTITLE1=The Big Neon Glitter\r\n" +
		"TTITLE2=Love\r\n" +
		".\r\n"

	e1, err := parseCDDBRead("data", "9e0e9180", typoRaw)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := parseCDDBRead("data", "9f0e9180", goodRaw)
	if err != nil {
		t.Fatal(err)
	}
	e3, err := parseCDDBRead("data", "9c0e9180", goodRaw)
	if err != nil {
		t.Fatal(err)
	}

	groups := deduplicateCDDBEntries([]cddbEntry{e1, e2, e3})
	if len(groups) != 2 {
		t.Fatalf("got %d unique groups, want 2", len(groups))
	}
	if groups[0].Count != 2 || groups[0].Entry.Tracks[1] != "The Big Neon Glitter" {
		t.Errorf("expected consensus entry first (count 2), got %+v", groups[0])
	}
	if groups[1].Count != 1 || groups[1].Entry.Tracks[1] != "The Big Neon" {
		t.Errorf("expected typo entry second (count 1), got %+v", groups[1])
	}
}
