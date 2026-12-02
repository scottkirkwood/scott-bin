package exif

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
)

var ErrNoOrientationTag = errors.New("no EXIF Orientation tag found to update in-place")

// ComposeOrientation returns the new EXIF Orientation (1..8) after rotating
// an image that currently has EXIF orientation `cur` by `cwDegrees` (90, 180, or 270) clockwise.
func ComposeOrientation(cur, cwDegrees int) int {
	if cur < 1 || cur > 8 {
		cur = 1
	}
	steps := ((cwDegrees / 90) % 4 + 4) % 4
	next90 := func(o int) int {
		switch o {
		case 1:
			return 6
		case 6:
			return 3
		case 3:
			return 8
		case 8:
			return 1
		case 2:
			return 7
		case 7:
			return 4
		case 4:
			return 5
		case 5:
			return 2
		default:
			return 1
		}
	}
	for i := 0; i < steps; i++ {
		cur = next90(cur)
	}
	return cur
}

// RotateJPEGInPlace losslessly rotates a JPEG by updating its EXIF Orientation tag (0x0112)
// in-place, preserving file modification time (mtime) and all image/metadata bytes.
// Returns (newOrientation, err).
func RotateJPEGInPlace(path string, cwDegrees int) (int, error) {
	if cwDegrees != 90 && cwDegrees != 180 && cwDegrees != 270 {
		return 0, errors.New("cwDegrees must be 90, 180, or 270")
	}

	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	origModTime := info.ModTime()

	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	var head [2]byte
	if _, err := f.ReadAt(head[:], 0); err != nil {
		return 0, err
	}
	if head[0] != 0xFF || head[1] != 0xD8 {
		return 0, errors.New("not a JPEG file")
	}

	offset := int64(2)
	var hdr [4]byte
	const maxScan = 2 * 1024 * 1024

	for offset < maxScan {
		if _, err := f.ReadAt(hdr[:2], offset); err != nil {
			break
		}
		if hdr[0] != 0xFF {
			break
		}
		for hdr[1] == 0xFF {
			offset++
			if _, err := f.ReadAt(hdr[:2], offset); err != nil {
				return 0, ErrNoOrientationTag
			}
		}
		marker := hdr[1]
		offset += 2
		if marker == 0xD9 || marker == 0xDA {
			break
		}
		if marker == 0x00 || (marker >= 0xD0 && marker <= 0xD7) {
			continue
		}
		if _, err := f.ReadAt(hdr[:2], offset); err != nil {
			break
		}
		segLen := int64(binary.BigEndian.Uint16(hdr[:2]))
		if segLen < 2 {
			break
		}
		dataOffset := offset + 2
		dataLen := segLen - 2

		if marker == 0xE1 && dataLen > 14 && dataLen <= 512*1024 {
			buf := make([]byte, dataLen)
			if _, err := f.ReadAt(buf, dataOffset); err == nil && bytes.HasPrefix(buf, []byte("Exif\x00\x00")) {
				tiffStart := dataOffset + 6
				tiff := buf[6:]
				valOffset, curOrient, bo, ok := findOrientationTagOffset(tiff)
				if ok {
					newOrient := ComposeOrientation(curOrient, cwDegrees)
					var newBytes [2]byte
					bo.PutUint16(newBytes[:], uint16(newOrient))
					if _, err := f.WriteAt(newBytes[:], tiffStart+valOffset); err != nil {
						return 0, err
					}
					_ = f.Close()
					_ = os.Chtimes(path, origModTime, origModTime)
					return newOrient, nil
				}
			}
		}

		offset += segLen
	}

	return 0, ErrNoOrientationTag
}

func findOrientationTagOffset(data []byte) (valOffset int64, curOrient int, bo binary.ByteOrder, ok bool) {
	if len(data) < 8 {
		return 0, 0, nil, false
	}
	switch {
	case data[0] == 'I' && data[1] == 'I':
		bo = binary.LittleEndian
	case data[0] == 'M' && data[1] == 'M':
		bo = binary.BigEndian
	default:
		return 0, 0, nil, false
	}
	if bo.Uint16(data[2:4]) != 0x002A {
		return 0, 0, nil, false
	}
	ifd0 := int(bo.Uint32(data[4:8]))
	if ifd0+2 > len(data) {
		return 0, 0, nil, false
	}
	count := int(bo.Uint16(data[ifd0 : ifd0+2]))
	entriesStart := ifd0 + 2
	if entriesStart+count*12 > len(data) {
		return 0, 0, nil, false
	}
	for i := 0; i < count; i++ {
		off := entriesStart + i*12
		e := data[off : off+12]
		tag := bo.Uint16(e[0:2])
		typ := bo.Uint16(e[2:4])
		cnt := bo.Uint32(e[4:8])
		if tag == tagOrientation && typ == 3 && cnt == 1 {
			cur := int(bo.Uint16(e[8:10]))
			return int64(off + 8), cur, bo, true
		}
	}
	return 0, 0, nil, false
}
