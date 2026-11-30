package exif

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

func buildMinimalJPEGWithExif(makeStr, modelStr, dateOrig string, orient uint16) []byte {
	// Build a minimal TIFF payload with IFD0 (Make, Model, Orientation, ExifIFD) + ExifIFD (DateTimeOriginal).
	var tiff bytes.Buffer
	bo := binary.LittleEndian

	// Header: II 2A 00, IFD0 at offset 8
	tiff.Write([]byte{'I', 'I', 0x2A, 0x00})
	binary.Write(&tiff, bo, uint32(8))

	// IFD0: 4 entries -> 2 + 4*12 + 4 = 54 bytes -> starts at 8, ends at 62
	const ifd0Count = 4
	dataOffset := uint32(8 + 2 + ifd0Count*12 + 4)

	var extra bytes.Buffer
	writeEntry := func(tag, typ uint16, cnt, val uint32) {
		binary.Write(&tiff, bo, tag)
		binary.Write(&tiff, bo, typ)
		binary.Write(&tiff, bo, cnt)
		binary.Write(&tiff, bo, val)
	}

	// Make
	makeBytes := append([]byte(makeStr), 0)
	makeOff := dataOffset + uint32(extra.Len())
	extra.Write(makeBytes)

	// Model
	modelBytes := append([]byte(modelStr), 0)
	modelOff := dataOffset + uint32(extra.Len())
	extra.Write(modelBytes)

	// ExifIFD offset
	exifIFDOff := dataOffset + uint32(extra.Len())

	binary.Write(&tiff, bo, uint16(ifd0Count))
	writeEntry(tagMake, 2, uint32(len(makeBytes)), makeOff)
	writeEntry(tagModel, 2, uint32(len(modelBytes)), modelOff)
	writeEntry(tagOrientation, 3, 1, uint32(orient))
	writeEntry(tagExifIFDPointer, 4, 1, exifIFDOff)
	binary.Write(&tiff, bo, uint32(0)) // next IFD
	tiff.Write(extra.Bytes())

	// ExifIFD: 1 entry (DateTimeOriginal)
	dateBytes := append([]byte(dateOrig), 0)
	dateOff := uint32(tiff.Len()) + 2 + 12 + 4
	binary.Write(&tiff, bo, uint16(1))
	writeEntry(tagDateTimeOriginal, 2, uint32(len(dateBytes)), dateOff)
	binary.Write(&tiff, bo, uint32(0))
	tiff.Write(dateBytes)

	// Wrap in JPEG SOI + APP1 + SOF0 + EOI
	var jpeg bytes.Buffer
	jpeg.Write([]byte{0xFF, 0xD8})

	app1Payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	jpeg.Write([]byte{0xFF, 0xE1})
	binary.Write(&jpeg, binary.BigEndian, uint16(len(app1Payload)+2))
	jpeg.Write(app1Payload)

	// SOF0: 1920x1080
	jpeg.Write([]byte{0xFF, 0xC0})
	binary.Write(&jpeg, binary.BigEndian, uint16(11))
	jpeg.WriteByte(8) // precision
	binary.Write(&jpeg, binary.BigEndian, uint16(1080))
	binary.Write(&jpeg, binary.BigEndian, uint16(1920))
	jpeg.WriteByte(3)
	jpeg.Write([]byte{1, 0x11, 0, 2, 0x11, 1, 3, 0x11, 1})

	jpeg.Write([]byte{0xFF, 0xD9})
	return jpeg.Bytes()
}

func TestParseJPEGExif(t *testing.T) {
	raw := buildMinimalJPEGWithExif("GoPro", "HERO3+ Black", "2014:07:19 11:22:33", 6)
	meta, err := Parse(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if meta.Make != "GoPro" {
		t.Errorf("Make = %q, want GoPro", meta.Make)
	}
	if meta.Model != "HERO3+ Black" {
		t.Errorf("Model = %q, want HERO3+ Black", meta.Model)
	}
	if meta.Orientation != 6 {
		t.Errorf("Orientation = %d, want 6", meta.Orientation)
	}
	if meta.Width != 1920 || meta.Height != 1080 {
		t.Errorf("Dimensions = %dx%d, want 1920x1080", meta.Width, meta.Height)
	}
	wantTime := time.Date(2014, 7, 19, 11, 22, 33, 0, time.UTC)
	if !meta.DateTimeOriginal.Equal(wantTime) {
		t.Errorf("DateTimeOriginal = %v, want %v", meta.DateTimeOriginal, wantTime)
	}
}
