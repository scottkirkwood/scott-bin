package exif

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"time"
)

// RotateJPEGLossless rotates a JPEG by 90, 180, or 270 degrees clockwise without re-encoding pixels.
// Unlike RotateJPEGInPlace, it:
//  1. Updates both IFD0 and IFD1 (embedded thumbnail) Orientation tags if present.
//  2. Losslessly injects an Orientation tag if the JPEG lacks an EXIF segment or lacks tag 0x0112.
//  3. Optionally updates file mtime (bumpMtime=true) so external watchers like Immich re-thumbnail it.
func RotateJPEGLossless(path string, cwDegrees int, bumpMtime bool) (int, error) {
	if cwDegrees != 90 && cwDegrees != 180 && cwDegrees != 270 {
		return 0, errors.New("cwDegrees must be 90, 180, or 270")
	}

	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	origModTime := info.ModTime()

	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	updated, newOrient, inPlaceOff, inPlaceBytes, err := rotateJPEGLosslessBytes(raw, cwDegrees)
	if err != nil {
		return 0, err
	}

	if len(inPlaceOff) > 0 {
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			return 0, err
		}
		for i, off := range inPlaceOff {
			if _, wErr := f.WriteAt(inPlaceBytes[i][:], off); wErr != nil {
				_ = f.Close()
				return 0, wErr
			}
		}
		if cErr := f.Close(); cErr != nil {
			return 0, cErr
		}
	} else {
		tmp := path + ".rot.tmp"
		if wErr := os.WriteFile(tmp, updated, info.Mode().Perm()); wErr != nil {
			return 0, wErr
		}
		if rErr := os.Rename(tmp, path); rErr != nil {
			_ = os.Remove(tmp)
			return 0, rErr
		}
	}

	if bumpMtime {
		now := time.Now()
		if !now.After(origModTime) {
			now = origModTime.Add(time.Second)
		}
		_ = os.Chtimes(path, now, now)
	} else {
		_ = os.Chtimes(path, origModTime, origModTime)
	}
	return newOrient, nil
}

func rotateJPEGLosslessBytes(raw []byte, cwDegrees int) (updated []byte, newOrient int, inPlaceOff []int64, inPlaceVals [][2]byte, err error) {
	if len(raw) < 4 || raw[0] != 0xFF || raw[1] != 0xD8 {
		if bytes.HasPrefix(raw, []byte("\x89PNG\r\n\x1a\n")) {
			return nil, 0, nil, nil, errors.New("file contains PNG data (misnamed .jpg); open Crop/Edit (c) to save as JPEG")
		}
		return nil, 0, nil, nil, errors.New("not a JPEG file")
	}

	segStart, segTotalLen, payload, found := findExifAPP1Segment(raw)
	if found {
		tiffStart := segStart + 4 + 6 // FF E1 + len(2) + "Exif\x00\x00"(6)
		tiff := payload[6:]
		valOff0, cur0, bo, ok0 := findOrientationTagOffset(tiff)
		if ok0 {
			newOrient = ComposeOrientation(cur0, cwDegrees)
			var b0 [2]byte
			bo.PutUint16(b0[:], uint16(newOrient))
			inPlaceOff = append(inPlaceOff, int64(tiffStart)+valOff0)
			inPlaceVals = append(inPlaceVals, b0)

			// Also update IFD1 orientation if present so embedded EXIF thumbnails match.
			if valOff1, _, ok1 := findIFD1OrientationOffset(tiff, bo); ok1 {
				inPlaceOff = append(inPlaceOff, int64(tiffStart)+valOff1)
				inPlaceVals = append(inPlaceVals, b0)
			}
			return nil, newOrient, inPlaceOff, inPlaceVals, nil
		}

		// EXIF TIFF exists, but IFD0 has no Orientation tag: relocate IFD0 to end of TIFF with 0x0112 added.
		newOrient = ComposeOrientation(1, cwDegrees)
		newTIFF, addErr := appendIFD0WithOrientation(tiff, newOrient)
		if addErr == nil && 6+len(newTIFF)+2 <= 0xFFFF {
			newPayload := append([]byte("Exif\x00\x00"), newTIFF...)
			newSeg := buildAPP1Segment(newPayload)
			out := make([]byte, 0, len(raw)-segTotalLen+len(newSeg))
			out = append(out, raw[:segStart]...)
			out = append(out, newSeg...)
			out = append(out, raw[segStart+segTotalLen:]...)
			return out, newOrient, nil, nil, nil
		}
	}

	// No EXIF APP1 block present: insert a minimal EXIF APP1 segment right after SOI (or APP0 JFIF).
	newOrient = ComposeOrientation(1, cwDegrees)
	app1 := buildMinimalExifAPP1(newOrient)
	insertPos := 2
	// If APP0 (FF E0) is immediately at byte 2, insert right after APP0 for best JFIF compatibility.
	if len(raw) >= 6 && raw[2] == 0xFF && raw[3] == 0xE0 {
		app0Len := int(binary.BigEndian.Uint16(raw[4:6]))
		if app0Len >= 2 && 4+app0Len <= len(raw) {
			insertPos = 4 + app0Len
		}
	}
	out := make([]byte, 0, len(raw)+len(app1))
	out = append(out, raw[:insertPos]...)
	out = append(out, app1...)
	out = append(out, raw[insertPos:]...)
	return out, newOrient, nil, nil, nil
}

func findIFD1OrientationOffset(data []byte, bo binary.ByteOrder) (int64, int, bool) {
	if len(data) < 8 {
		return 0, 0, false
	}
	ifd0 := int(bo.Uint32(data[4:8]))
	if ifd0 < 0 || ifd0+2 > len(data) {
		return 0, 0, false
	}
	count0 := int(bo.Uint16(data[ifd0 : ifd0+2]))
	nextPtrPos := ifd0 + 2 + count0*12
	if nextPtrPos+4 > len(data) {
		return 0, 0, false
	}
	ifd1 := int(bo.Uint32(data[nextPtrPos : nextPtrPos+4]))
	if ifd1 <= 0 || ifd1+2 > len(data) {
		return 0, 0, false
	}
	count1 := int(bo.Uint16(data[ifd1 : ifd1+2]))
	entriesStart := ifd1 + 2
	if entriesStart+count1*12 > len(data) {
		return 0, 0, false
	}
	for i := 0; i < count1; i++ {
		off := entriesStart + i*12
		e := data[off : off+12]
		tag := bo.Uint16(e[0:2])
		typ := bo.Uint16(e[2:4])
		cnt := bo.Uint32(e[4:8])
		if tag == tagOrientation && typ == 3 && cnt == 1 {
			cur := int(bo.Uint16(e[8:10]))
			return int64(off + 8), cur, true
		}
	}
	return 0, 0, false
}

func appendIFD0WithOrientation(tiff []byte, orient int) ([]byte, error) {
	if len(tiff) < 8 {
		return nil, errors.New("tiff too short")
	}
	var bo binary.ByteOrder
	switch {
	case tiff[0] == 'I' && tiff[1] == 'I':
		bo = binary.LittleEndian
	case tiff[0] == 'M' && tiff[1] == 'M':
		bo = binary.BigEndian
	default:
		return nil, errors.New("invalid tiff endian")
	}
	if bo.Uint16(tiff[2:4]) != 0x002A {
		return nil, errors.New("invalid tiff magic")
	}
	ifd0 := int(bo.Uint32(tiff[4:8]))
	if ifd0 < 0 || ifd0+2 > len(tiff) {
		return nil, errors.New("invalid ifd0")
	}
	count := int(bo.Uint16(tiff[ifd0 : ifd0+2]))
	endEntries := ifd0 + 2 + count*12
	if endEntries+4 > len(tiff) {
		return nil, errors.New("truncated ifd0")
	}
	nextIFD := tiff[endEntries : endEntries+4]

	var orientEntry [12]byte
	bo.PutUint16(orientEntry[0:2], tagOrientation)
	bo.PutUint16(orientEntry[2:4], 3) // SHORT
	bo.PutUint32(orientEntry[4:8], 1)
	bo.PutUint16(orientEntry[8:10], uint16(orient))

	out := make([]byte, len(tiff))
	copy(out, tiff)
	if len(out)%2 == 1 {
		out = append(out, 0)
	}
	newIFD0Offset := uint32(len(out))
	bo.PutUint32(out[4:8], newIFD0Offset)

	var cntBuf [2]byte
	bo.PutUint16(cntBuf[:], uint16(count+1))
	out = append(out, cntBuf[:]...)

	inserted := false
	for i := 0; i < count; i++ {
		e := tiff[ifd0+2+i*12 : ifd0+2+(i+1)*12]
		tag := bo.Uint16(e[0:2])
		if !inserted && tag > tagOrientation {
			out = append(out, orientEntry[:]...)
			inserted = true
		}
		out = append(out, e...)
	}
	if !inserted {
		out = append(out, orientEntry[:]...)
	}
	out = append(out, nextIFD...)
	return out, nil
}

func buildMinimalExifAPP1(orient int) []byte {
	// "Exif\x00\x00" (6) + TIFF header (8) + count (2) + 1 entry (12) + nextIFD (4) = 32 bytes
	payload := make([]byte, 32)
	copy(payload[0:6], "Exif\x00\x00")
	tiff := payload[6:]
	tiff[0], tiff[1] = 'I', 'I'
	binary.LittleEndian.PutUint16(tiff[2:4], 0x002A)
	binary.LittleEndian.PutUint32(tiff[4:8], 8) // IFD0 starts at byte 8
	binary.LittleEndian.PutUint16(tiff[8:10], 1)
	binary.LittleEndian.PutUint16(tiff[10:12], tagOrientation)
	binary.LittleEndian.PutUint16(tiff[12:14], 3) // SHORT
	binary.LittleEndian.PutUint32(tiff[14:18], 1)
	binary.LittleEndian.PutUint16(tiff[18:20], uint16(orient))
	// nextIFD at tiff[22:26] is already 0
	return buildAPP1Segment(payload)
}

func buildAPP1Segment(payload []byte) []byte {
	segLen := len(payload) + 2
	out := make([]byte, 4+len(payload))
	out[0] = 0xFF
	out[1] = 0xE1
	binary.BigEndian.PutUint16(out[2:4], uint16(segLen))
	copy(out[4:], payload)
	return out
}

func findExifAPP1Segment(raw []byte) (segStart, segTotalLen int, payload []byte, ok bool) {
	offset := 2
	for offset+4 <= len(raw) {
		if raw[offset] != 0xFF {
			break
		}
		markerPos := offset
		for offset < len(raw) && raw[offset] == 0xFF {
			offset++
		}
		if offset >= len(raw) {
			break
		}
		marker := raw[offset]
		offset++
		if marker == 0xD9 || marker == 0xDA {
			break
		}
		if marker == 0x00 || (marker >= 0xD0 && marker <= 0xD7) {
			continue
		}
		if offset+2 > len(raw) {
			break
		}
		segLen := int(binary.BigEndian.Uint16(raw[offset : offset+2]))
		if segLen < 2 || offset+segLen > len(raw) {
			break
		}
		p := raw[offset+2 : offset+segLen]
		if marker == 0xE1 && bytes.HasPrefix(p, []byte("Exif\x00\x00")) {
			total := (offset + segLen) - markerPos
			return markerPos, total, p, true
		}
		offset += segLen
	}
	return 0, 0, nil, false
}

// ExtractExifAPP1 returns a copy of the Exif APP1 payload ("Exif\x00\x00...") from raw JPEG bytes, or nil if none.
func ExtractExifAPP1(raw []byte) []byte {
	if len(raw) < 4 || raw[0] != 0xFF || raw[1] != 0xD8 {
		return nil
	}
	_, _, payload, ok := findExifAPP1Segment(raw)
	if !ok {
		return nil
	}
	cp := make([]byte, len(payload))
	copy(cp, payload)
	return cp
}

// NormalizeExifPayloadForEditedJPEG clones an Exif APP1 payload ("Exif\x00\x00..."), sets Orientation=1,
// updates pixel dimensions if present, and detaches any stale embedded IFD1 thumbnail pointer so viewers
// never display an uncropped thumbnail.
func NormalizeExifPayloadForEditedJPEG(payload []byte, width, height int) []byte {
	if len(payload) < 14 || !bytes.HasPrefix(payload, []byte("Exif\x00\x00")) {
		return nil
	}
	out := make([]byte, len(payload))
	copy(out, payload)
	tiff := out[6:]

	var bo binary.ByteOrder
	switch {
	case tiff[0] == 'I' && tiff[1] == 'I':
		bo = binary.LittleEndian
	case tiff[0] == 'M' && tiff[1] == 'M':
		bo = binary.BigEndian
	default:
		return out
	}
	if bo.Uint16(tiff[2:4]) != 0x002A {
		return out
	}
	ifd0 := int(bo.Uint32(tiff[4:8]))
	if ifd0 < 0 || ifd0+2 > len(tiff) {
		return out
	}
	count := int(bo.Uint16(tiff[ifd0 : ifd0+2]))
	end0 := ifd0 + 2 + count*12
	if end0+4 > len(tiff) {
		return out
	}

	var exifSubIFD int
	for i := 0; i < count; i++ {
		e := tiff[ifd0+2+i*12 : ifd0+2+(i+1)*12]
		tag := bo.Uint16(e[0:2])
		typ := bo.Uint16(e[2:4])
		cnt := bo.Uint32(e[4:8])
		switch tag {
		case tagOrientation:
			if typ == 3 && cnt == 1 {
				bo.PutUint16(e[8:10], 1)
			}
		case tagImageWidth:
			writeShortOrLong(e, typ, cnt, uint32(width), bo)
		case tagImageLength:
			writeShortOrLong(e, typ, cnt, uint32(height), bo)
		case tagExifIFDPointer:
			if v, ok := readUint(e[8:12], typ, bo); ok {
				exifSubIFD = int(v)
			}
		}
	}
	// Detach IFD1 pointer so stale uncropped embedded thumbnail is not shown.
	bo.PutUint32(tiff[end0:end0+4], 0)

	if exifSubIFD > 0 && exifSubIFD+2 <= len(tiff) {
		subCount := int(bo.Uint16(tiff[exifSubIFD : exifSubIFD+2]))
		if exifSubIFD+2+subCount*12 <= len(tiff) {
			for i := 0; i < subCount; i++ {
				e := tiff[exifSubIFD+2+i*12 : exifSubIFD+2+(i+1)*12]
				tag := bo.Uint16(e[0:2])
				typ := bo.Uint16(e[2:4])
				cnt := bo.Uint32(e[4:8])
				switch tag {
				case tagPixelXDimension:
					writeShortOrLong(e, typ, cnt, uint32(width), bo)
				case tagPixelYDimension:
					writeShortOrLong(e, typ, cnt, uint32(height), bo)
				}
			}
		}
	}
	return out
}

func writeShortOrLong(entry []byte, typ uint16, cnt uint32, val uint32, bo binary.ByteOrder) {
	if cnt != 1 {
		return
	}
	switch typ {
	case 3:
		if val <= 0xFFFF {
			bo.PutUint16(entry[8:10], uint16(val))
		}
	case 4:
		bo.PutUint32(entry[8:12], val)
	}
}

// InjectExifAPP1 inserts an Exif APP1 payload ("Exif\x00\x00...") into a freshly encoded JPEG.
func InjectExifAPP1(encodedJPEG []byte, payload []byte) []byte {
	if len(payload) == 0 || len(payload)+2 > 0xFFFF || len(encodedJPEG) < 4 || encodedJPEG[0] != 0xFF || encodedJPEG[1] != 0xD8 {
		return encodedJPEG
	}
	seg := buildAPP1Segment(payload)
	insertPos := 2
	if len(encodedJPEG) >= 6 && encodedJPEG[2] == 0xFF && encodedJPEG[3] == 0xE0 {
		app0Len := int(binary.BigEndian.Uint16(encodedJPEG[4:6]))
		if app0Len >= 2 && 4+app0Len <= len(encodedJPEG) {
			insertPos = 4 + app0Len
		}
	}
	out := make([]byte, 0, len(encodedJPEG)+len(seg))
	out = append(out, encodedJPEG[:insertPos]...)
	out = append(out, seg...)
	out = append(out, encodedJPEG[insertPos:]...)
	return out
}
