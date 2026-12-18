package xmp

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const sampleDarktableXMP = `<?xml version="1.0" encoding="UTF-8"?>
<x:xmpmeta xmlns:x="adobe:ns:meta/" x:xmptk="XMP Core 4.4.0-Exiv2">
 <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
  <rdf:Description rdf:about=""
    xmlns:exif="http://ns.adobe.com/exif/1.0/"
    xmlns:xmp="http://ns.adobe.com/xap/1.0/"
    xmlns:xmpMM="http://ns.adobe.com/xap/1.0/mm/"
    xmlns:darktable="http://darktable.sf.net/"
    xmlns:dc="http://purl.org/dc/elements/1.1/"
    xmlns:lr="http://ns.adobe.com/lightroom/1.0/"
   exif:DateTimeOriginal="2006:01:28 17:15:39.000"
   xmp:Rating="2"
   xmpMM:DerivedFrom="IMG_0009.JPG"
   darktable:import_timestamp="63931595729884049"
   darktable:history_end="2">
   <darktable:history>
    <rdf:Seq>
     <rdf:li darktable:num="0" darktable:operation="flip" darktable:enabled="1"/>
     <rdf:li darktable:num="1" darktable:operation="exposure" darktable:enabled="1"/>
    </rdf:Seq>
   </darktable:history>
   <dc:creator>
    <rdf:Seq>
     <rdf:li>Scott Kirkwood</rdf:li>
    </rdf:Seq>
   </dc:creator>
   <dc:subject>
    <rdf:Bag>
     <rdf:li>darktable</rdf:li>
     <rdf:li>format</rdf:li>
     <rdf:li>jpg</rdf:li>
     <rdf:li>Sharp</rdf:li>
     <rdf:li>Highlight</rdf:li>
     <rdf:li>Vacation</rdf:li>
    </rdf:Bag>
   </dc:subject>
   <lr:hierarchicalSubject>
    <rdf:Bag>
     <rdf:li>darktable|format|jpg</rdf:li>
     <rdf:li>AI|Focus|Sharp</rdf:li>
     <rdf:li>AI|Highlight</rdf:li>
    </rdf:Bag>
   </lr:hierarchicalSubject>
  </rdf:Description>
 </rdf:RDF>
</x:xmpmeta>
`

func TestParseAndUpdateDarktableXMP(t *testing.T) {
	doc := ParseString(sampleDarktableXMP)
	if doc.Rating != 2 || !doc.HasRating {
		t.Fatalf("Rating = %d (has=%v), want 2", doc.Rating, doc.HasRating)
	}
	if doc.DateTimeOriginal != "2006:01:28 17:15:39.000" {
		t.Errorf("DateTimeOriginal = %q", doc.DateTimeOriginal)
	}
	wantTags := []string{"AI|Focus|Sharp", "AI|Highlight", "Vacation"}
	if !reflect.DeepEqual(doc.Tags, wantTags) {
		t.Errorf("Tags = %v, want %v", doc.Tags, wantTags)
	}

	// Apply rating, comment, add Album tag, remove AI|Focus|Sharp, and reset darktable flip.
	newRating := 4
	newDesc := "Sunset at <Magens Bay> & beach"
	orient := 6
	updated := UpdateString(sampleDarktableXMP, Patch{
		Rating:             &newRating,
		Description:        &newDesc,
		AddTags:            []string{"Album|USVI Trip"},
		RemoveTags:         []string{"AI|Focus|Sharp"},
		Orientation:        &orient,
		ResetDarktableFlip: true,
	})

	if !strings.Contains(updated, "Scott Kirkwood") {
		t.Errorf("expected dc:creator preserved")
	}
	if !strings.Contains(updated, "darktable|format|jpg") {
		t.Errorf("expected internal darktable|format|jpg tag preserved")
	}
	if strings.Contains(updated, `darktable:operation="flip"`) {
		t.Errorf("expected flip history operation stripped:\n%s", updated)
	}
	if !strings.Contains(updated, `darktable:operation="exposure"`) {
		t.Errorf("expected exposure history operation preserved:\n%s", updated)
	}

	doc2 := ParseString(updated)
	if doc2.Rating != 4 {
		t.Errorf("updated Rating = %d, want 4", doc2.Rating)
	}
	if doc2.Orientation != 6 {
		t.Errorf("updated Orientation = %d, want 6", doc2.Orientation)
	}
	if doc2.Description != newDesc {
		t.Errorf("updated Description = %q, want %q", doc2.Description, newDesc)
	}
	wantTags2 := []string{"AI|Highlight", "Vacation", "Album|USVI Trip"}
	if !reflect.DeepEqual(doc2.Tags, wantTags2) {
		t.Errorf("updated Tags = %v, want %v", doc2.Tags, wantTags2)
	}

	// Clearing description should remove <dc:description>.
	empty := ""
	updated2 := UpdateString(updated, Patch{Description: &empty})
	if ParseString(updated2).Description != "" || strings.Contains(updated2, "<dc:description>") {
		t.Errorf("expected description cleared:\n%s", updated2)
	}
}

func TestUpdateFileCreatesAndUpdatesSidecar(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "IMG_1234.JPG.xmp")

	r := 5
	desc := "Great shot"
	if err := UpdateFile(p, Patch{
		Rating:      &r,
		Description: &desc,
		AddTags:     []string{"Album|Favorites", "Family"},
	}); err != nil {
		t.Fatalf("UpdateFile create failed: %v", err)
	}

	doc, err := ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Rating != 5 || doc.Description != "Great shot" {
		t.Fatalf("unexpected doc: %+v", doc)
	}
	if !reflect.DeepEqual(doc.Tags, []string{"Album|Favorites", "Family"}) {
		t.Fatalf("unexpected tags: %v", doc.Tags)
	}
}

func TestDarktableDefaultOneStarTreatedAsUnstarredAndXMPGPS(t *testing.T) {
	dtAutoOneStar := `<?xml version="1.0" encoding="UTF-8"?>
<x:xmpmeta xmlns:x="adobe:ns:meta/">
 <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
  <rdf:Description rdf:about=""
    xmlns:exif="http://ns.adobe.com/exif/1.0/"
    xmlns:xmp="http://ns.adobe.com/xap/1.0/"
    xmlns:darktable="http://darktable.sf.net/"
    xmp:Rating="1"
    exif:GPSLatitude="43,27.7620N"
    exif:GPSLongitude="80,35.5020W"
    darktable:import_timestamp="63931595729884049">
  </rdf:Description>
 </rdf:RDF>
</x:xmpmeta>`

	doc := ParseString(dtAutoOneStar)
	if doc.Rating != 0 || doc.HasRating {
		t.Fatalf("expected darktable auto-1-star to parse as unstarred (0), got Rating=%d HasRating=%v", doc.Rating, doc.HasRating)
	}
	if !doc.HasGPS || doc.Lat < 43.46 || doc.Lat > 43.47 || doc.Lon > -80.59 || doc.Lon < -80.60 {
		t.Fatalf("expected parsed XMP GPS (43.4627, -80.5917), got HasGPS=%v Lat=%f Lon=%f", doc.HasGPS, doc.Lat, doc.Lon)
	}

	// Explicitly rating 1 star in photos UI must persist as 1 star (distinct from unstarred).
	one := 1
	explicitOne := UpdateString(dtAutoOneStar, Patch{Rating: &one})
	docOne := ParseString(explicitOne)
	if docOne.Rating != 1 || !docOne.HasRating {
		t.Fatalf("expected explicit 1-star to parse as 1, got Rating=%d HasRating=%v\n%s", docOne.Rating, docOne.HasRating, explicitOne)
	}

	// Clearing back to 0 stars must parse as unstarred (0).
	zero := 0
	cleared := UpdateString(explicitOne, Patch{Rating: &zero})
	docZero := ParseString(cleared)
	if docZero.Rating != 0 {
		t.Fatalf("expected cleared rating to be 0, got %d\n%s", docZero.Rating, cleared)
	}
}

