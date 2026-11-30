package exif

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// Metadata holds extracted EXIF and image header metadata.
type Metadata struct {
	Make              string
	Model             string
	DateTimeOriginal  time.Time
	DateTimeDigitized time.Time
	DateTime          time.Time
	Orientation       int
	Width             int
	Height            int
	HasGPS            bool
	GPSLat            float64
	GPSLon            float64
	PreviewOffset     int64
	PreviewLength     int64
}

// BestDate returns the most authoritative EXIF timestamp available.
func (m Metadata) BestDate() (time.Time, string) {
	if !m.DateTimeOriginal.IsZero() {
		return m.DateTimeOriginal, "exif_original"
	}
	if !m.DateTimeDigitized.IsZero() {
		return m.DateTimeDigitized, "exif_digitized"
	}
	if !m.DateTime.IsZero() {
		return m.DateTime, "exif_modify"
	}
	return time.Time{}, ""
}

// ParseFile reads EXIF and header dimensions from a JPEG, TIFF, or CR2 file.
func ParseFile(path string) (Metadata, error) {
	f, err := os.Open(path)
	if err != nil {
		return Metadata{}, err
	}
	defer f.Close()
	return Parse(f)
}

// Parse reads EXIF and header dimensions from r.
func Parse(r io.ReaderAt) (Metadata, error) {
	var head [16]byte
	n, err := r.ReadAt(head[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return Metadata{}, err
	}
	if n < 4 {
		return Metadata{}, errors.New("file too short")
	}

	// JPEG SOI: FF D8
	if head[0] == 0xFF && head[1] == 0xD8 {
		return parseJPEG(r)
	}

	// TIFF / CR2: II 2A 00 or MM 00 2A
	if (head[0] == 'I' && head[1] == 'I' && head[2] == 0x2A && head[3] == 0x00) ||
		(head[0] == 'M' && head[1] == 'M' && head[2] == 0x00 && head[3] == 0x2A) {
		// Read up to 256KB for TIFF/CR2 IFDs (IFDs are near the start).
		buf := make([]byte, 256*1024)
		nr, err := r.ReadAt(buf, 0)
		if err != nil && !errors.Is(err, io.EOF) {
			return Metadata{}, err
		}
		return parseTIFF(buf[:nr])
	}

	return Metadata{}, errors.New("unsupported format for exif")
}

func parseJPEG(r io.ReaderAt) (Metadata, error) {
	var meta Metadata
	offset := int64(2) // after FF D8
	var hdr [4]byte

	// Limit scan to first 2MB to avoid reading huge corrupt files.
	const maxScan = 2 * 1024 * 1024
	for offset < maxScan {
		if _, err := r.ReadAt(hdr[:2], offset); err != nil {
			break
		}
		// Skip padding FF bytes.
		if hdr[0] != 0xFF {
			break
		}
		for hdr[1] == 0xFF {
			offset++
			if _, err := r.ReadAt(hdr[:2], offset); err != nil {
				return meta, nil
			}
		}
		marker := hdr[1]
		offset += 2

		// EOI or SOS: stop scanning headers.
		if marker == 0xD9 || marker == 0xDA {
			break
		}
		// Standalone markers without length.
		if marker == 0x00 || (marker >= 0xD0 && marker <= 0xD7) {
			continue
		}

		if _, err := r.ReadAt(hdr[:2], offset); err != nil {
			break
		}
		segLen := int64(binary.BigEndian.Uint16(hdr[:2]))
		if segLen < 2 {
			break
		}
		dataOffset := offset + 2
		dataLen := segLen - 2

		if marker == 0xE1 && dataLen > 6 {
			// APP1: check for Exif\x00\x00
			if dataLen <= 512*1024 {
				buf := make([]byte, dataLen)
				if _, err := r.ReadAt(buf, dataOffset); err == nil {
					if bytes.HasPrefix(buf, []byte("Exif\x00\x00")) {
						tiffMeta, err := parseTIFF(buf[6:])
						if err == nil {
							mergeMeta(&meta, tiffMeta)
						}
					}
				}
			}
		} else if (marker == 0xC0 || marker == 0xC1 || marker == 0xC2) && dataLen >= 5 {
			// SOF0 / SOF1 / SOF2: precision(1), height(2), width(2)
			var sof [5]byte
			if _, err := r.ReadAt(sof[:], dataOffset); err == nil {
				h := int(binary.BigEndian.Uint16(sof[1:3]))
				w := int(binary.BigEndian.Uint16(sof[3:5]))
				if w > 0 && h > 0 {
					meta.Width = w
					meta.Height = h
				}
			}
		}

		offset += segLen
	}

	return meta, nil
}

func mergeMeta(dst *Metadata, src Metadata) {
	if dst.Make == "" {
		dst.Make = src.Make
	}
	if dst.Model == "" {
		dst.Model = src.Model
	}
	if dst.DateTimeOriginal.IsZero() {
		dst.DateTimeOriginal = src.DateTimeOriginal
	}
	if dst.DateTimeDigitized.IsZero() {
		dst.DateTimeDigitized = src.DateTimeDigitized
	}
	if dst.DateTime.IsZero() {
		dst.DateTime = src.DateTime
	}
	if dst.Orientation == 0 {
		dst.Orientation = src.Orientation
	}
	if dst.Width == 0 {
		dst.Width = src.Width
	}
	if dst.Height == 0 {
		dst.Height = src.Height
	}
	if !dst.HasGPS && src.HasGPS {
		dst.HasGPS = true
		dst.GPSLat = src.GPSLat
		dst.GPSLon = src.GPSLon
	}
}

func parseTIFF(data []byte) (Metadata, error) {
	var meta Metadata
	if len(data) < 8 {
		return meta, errors.New("tiff header too short")
	}

	var bo binary.ByteOrder
	switch {
	case data[0] == 'I' && data[1] == 'I':
		bo = binary.LittleEndian
	case data[0] == 'M' && data[1] == 'M':
		bo = binary.BigEndian
	default:
		return meta, errors.New("invalid tiff byte order")
	}

	if bo.Uint16(data[2:4]) != 0x002A {
		return meta, errors.New("invalid tiff magic")
	}

	ifd0Offset := bo.Uint32(data[4:8])
	exifOffset, gpsOffset, stripOff, stripLen := parseIFD(data, bo, ifd0Offset, &meta, ifdKindPrimary)

	if exifOffset > 0 {
		parseIFD(data, bo, exifOffset, &meta, ifdKindExif)
	}
	if gpsOffset > 0 {
		parseIFD(data, bo, gpsOffset, &meta, ifdKindGPS)
	}
	if stripOff > 0 && stripLen > 0 {
		meta.PreviewOffset = int64(stripOff)
		meta.PreviewLength = int64(stripLen)
	}

	return meta, nil
}

type ifdKind int

const (
	ifdKindPrimary ifdKind = iota
	ifdKindExif
	ifdKindGPS
)

const (
	tagImageWidth       = 0x0100
	tagImageLength      = 0x0101
	tagMake             = 0x010F
	tagModel            = 0x0110
	tagStripOffsets     = 0x0111
	tagOrientation      = 0x0112
	tagStripByteCounts  = 0x0117
	tagDateTime         = 0x0132
	tagExifIFDPointer   = 0x8769
	tagGPSIFDPointer    = 0x8825
	tagDateTimeOriginal = 0x9003
	tagDateTimeDigitiz  = 0x9004
	tagPixelXDimension  = 0xA002
	tagPixelYDimension  = 0xA003

	tagGPSLatRef = 0x0001
	tagGPSLat    = 0x0002
	tagGPSLonRef = 0x0003
	tagGPSLon    = 0x0004
)

func typeSize(t uint16) int {
	switch t {
	case 1, 2, 6, 7: // BYTE, ASCII, SBYTE, UNDEFINED
		return 1
	case 3, 8: // SHORT, SSHORT
		return 2
	case 4, 9, 11: // LONG, SLONG, FLOAT
		return 4
	case 5, 10, 12: // RATIONAL, SRATIONAL, DOUBLE
		return 8
	default:
		return 0
	}
}

func parseIFD(data []byte, bo binary.ByteOrder, offset uint32, meta *Metadata, kind ifdKind) (exifOff, gpsOff, stripOff, stripLen uint32) {
	if int(offset)+2 > len(data) {
		return
	}
	count := int(bo.Uint16(data[offset : offset+2]))
	entriesStart := int(offset) + 2
	if entriesStart+count*12 > len(data) {
		return
	}

	var latRef, lonRef string
	var latVals, lonVals []float64

	for i := 0; i < count; i++ {
		e := data[entriesStart+i*12 : entriesStart+(i+1)*12]
		tag := bo.Uint16(e[0:2])
		typ := bo.Uint16(e[2:4])
		cnt := bo.Uint32(e[4:8])
		valBytes := e[8:12]

		sz := typeSize(typ)
		if sz == 0 {
			continue
		}
		totalBytes := int64(cnt) * int64(sz)
		var raw []byte
		if totalBytes <= 4 {
			raw = valBytes[:totalBytes]
		} else {
			ptr := int(bo.Uint32(valBytes))
			if ptr < 0 || int64(ptr)+totalBytes > int64(len(data)) {
				continue
			}
			raw = data[ptr : ptr+int(totalBytes)]
		}

		switch kind {
		case ifdKindPrimary:
			switch tag {
			case tagMake:
				if typ == 2 {
					meta.Make = cleanASCII(raw)
				}
			case tagModel:
				if typ == 2 {
					meta.Model = cleanASCII(raw)
				}
			case tagOrientation:
				if v, ok := readUint(raw, typ, bo); ok {
					meta.Orientation = int(v)
				}
			case tagDateTime:
				if typ == 2 {
					if t, ok := parseExifDate(cleanASCII(raw)); ok {
						meta.DateTime = t
					}
				}
			case tagImageWidth:
				if v, ok := readUint(raw, typ, bo); ok && meta.Width == 0 {
					meta.Width = int(v)
				}
			case tagImageLength:
				if v, ok := readUint(raw, typ, bo); ok && meta.Height == 0 {
					meta.Height = int(v)
				}
			case tagExifIFDPointer:
				if v, ok := readUint(raw, typ, bo); ok {
					exifOff = v
				}
			case tagGPSIFDPointer:
				if v, ok := readUint(raw, typ, bo); ok {
					gpsOff = v
				}
			case tagStripOffsets:
				if v, ok := readUint(raw, typ, bo); ok {
					stripOff = v
				}
			case tagStripByteCounts:
				if v, ok := readUint(raw, typ, bo); ok {
					stripLen = v
				}
			}
		case ifdKindExif:
			switch tag {
			case tagDateTimeOriginal:
				if typ == 2 {
					if t, ok := parseExifDate(cleanASCII(raw)); ok {
						meta.DateTimeOriginal = t
					}
				}
			case tagDateTimeDigitiz:
				if typ == 2 {
					if t, ok := parseExifDate(cleanASCII(raw)); ok {
						meta.DateTimeDigitized = t
					}
				}
			case tagPixelXDimension:
				if v, ok := readUint(raw, typ, bo); ok && meta.Width == 0 {
					meta.Width = int(v)
				}
			case tagPixelYDimension:
				if v, ok := readUint(raw, typ, bo); ok && meta.Height == 0 {
					meta.Height = int(v)
				}
			}
		case ifdKindGPS:
			switch tag {
			case tagGPSLatRef:
				if typ == 2 {
					latRef = cleanASCII(raw)
				}
			case tagGPSLonRef:
				if typ == 2 {
					lonRef = cleanASCII(raw)
				}
			case tagGPSLat:
				if typ == 5 && cnt == 3 {
					latVals = readRationals(raw, bo, 3)
				}
			case tagGPSLon:
				if typ == 5 && cnt == 3 {
					lonVals = readRationals(raw, bo, 3)
				}
			}
		}
	}

	if kind == ifdKindGPS && len(latVals) == 3 && len(lonVals) == 3 {
		lat := dmsToDecimal(latVals[0], latVals[1], latVals[2], latRef == "S")
		lon := dmsToDecimal(lonVals[0], lonVals[1], lonVals[2], lonRef == "W")
		if lat != 0 || lon != 0 {
			meta.HasGPS = true
			meta.GPSLat = lat
			meta.GPSLon = lon
		}
	}

	return
}

func readUint(raw []byte, typ uint16, bo binary.ByteOrder) (uint32, bool) {
	switch typ {
	case 3: // SHORT
		if len(raw) >= 2 {
			return uint32(bo.Uint16(raw[:2])), true
		}
	case 4: // LONG
		if len(raw) >= 4 {
			return bo.Uint32(raw[:4]), true
		}
	}
	return 0, false
}

func readRationals(raw []byte, bo binary.ByteOrder, count int) []float64 {
	if len(raw) < count*8 {
		return nil
	}
	out := make([]float64, count)
	for i := 0; i < count; i++ {
		num := bo.Uint32(raw[i*8 : i*8+4])
		den := bo.Uint32(raw[i*8+4 : i*8+8])
		if den == 0 {
			out[i] = 0
		} else {
			out[i] = float64(num) / float64(den)
		}
	}
	return out
}

func dmsToDecimal(d, m, s float64, neg bool) float64 {
	val := d + m/60.0 + s/3600.0
	if neg {
		val = -val
	}
	return val
}

func cleanASCII(b []byte) string {
	if idx := bytes.IndexByte(b, 0); idx >= 0 {
		b = b[:idx]
	}
	return strings.TrimSpace(string(b))
}

func parseExifDate(s string) (time.Time, bool) {
	if s == "" || strings.HasPrefix(s, "0000:00:00") {
		return time.Time{}, false
	}
	// Standard EXIF format: "2006:01:02 15:04:05"
	if len(s) >= 19 {
		s = s[:19]
		// Normalize any '-' in date part to ':'
		parts := strings.SplitN(s, " ", 2)
		if len(parts) == 2 {
			datePart := strings.ReplaceAll(parts[0], "-", ":")
			t, err := time.Parse("2006:01:02 15:04:05", fmt.Sprintf("%s %s", datePart, parts[1]))
			if err == nil {
				return t, true
			}
		}
	}
	// Fallback: YYYY:MM:DD
	if len(s) == 10 {
		if y, err := strconv.Atoi(s[0:4]); err == nil && y > 0 {
			if t, err := time.Parse("2006:01:02", strings.ReplaceAll(s, "-", ":")); err == nil {
				return t, true
			}
		}
	}
	return time.Time{}, false
}
