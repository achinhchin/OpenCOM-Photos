// Package exif is a minimal, defensive EXIF reader for JPEG files (stdlib only).
//
// It reads just the tags the app needs: capture time, its offset, orientation,
// artist, camera make/model and body serial. Every offset and count is checked
// against the buffer, so malformed input returns an error instead of panicking.
package exif

import (
	"encoding/binary"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Info holds the tags we read. Strings are trimmed, valid UTF-8, without
// control characters and at most MaxString bytes. Empty means "not present".
type Info struct {
	DateTimeOriginal   string // "YYYY:MM:DD HH:MM:SS" (Exif SubIFD 0x9003)
	DateTime           string // IFD0 0x0132, fallback for DateTimeOriginal
	OffsetTimeOriginal string // e.g. "+07:00" (Exif SubIFD 0x9011)
	Orientation        int    // 1..8; 1 when missing or invalid
	Artist             string // IFD0 0x013B
	Make               string // IFD0 0x010F
	Model              string // IFD0 0x0110
	BodySerialNumber   string // Exif SubIFD 0xA431
}

const (
	MaxString     = 128 // longest string we keep
	maxEntries    = 512 // IFD entry count cap
	maxSegments   = 256 // JPEG marker segments scanned before giving up
	tagOrient     = 0x0112
	tagArtist     = 0x013B
	tagMake       = 0x010F
	tagModel      = 0x0110
	tagDateTime   = 0x0132
	tagExifIFD    = 0x8769
	tagDTOriginal = 0x9003
	tagOffsetOrig = 0x9011
	tagBodySerial = 0xA431
	typeASCII     = 2
	typeShort     = 3
	typeLong      = 4
)

var (
	ErrNotJPEG = errors.New("exif: not a JPEG")
	ErrNoExif  = errors.New("exif: no EXIF data")
	ErrBad     = errors.New("exif: malformed EXIF data")
)

// Parse scans a JPEG's marker segments (up to the image data) for the APP1
// Exif segment and parses it. It returns ErrNoExif when there is none.
func Parse(jpeg []byte) (*Info, error) {
	if len(jpeg) < 4 || jpeg[0] != 0xFF || jpeg[1] != 0xD8 {
		return nil, ErrNotJPEG
	}
	p := 2
	for n := 0; n < maxSegments; n++ {
		// Skip fill bytes before a marker.
		if p >= len(jpeg) || jpeg[p] != 0xFF {
			return nil, ErrNoExif
		}
		for p < len(jpeg) && jpeg[p] == 0xFF {
			p++
		}
		if p >= len(jpeg) {
			return nil, ErrNoExif
		}
		m := jpeg[p]
		p++
		switch {
		case m == 0xD8 || m == 0x01 || (m >= 0xD0 && m <= 0xD7):
			continue // markers without a length
		case m == 0xDA || m == 0xD9: // start of scan / end of image
			return nil, ErrNoExif
		}
		if p+2 > len(jpeg) {
			return nil, ErrNoExif
		}
		l := int(binary.BigEndian.Uint16(jpeg[p:]))
		if l < 2 || p+l > len(jpeg) {
			return nil, ErrNoExif
		}
		seg := jpeg[p+2 : p+l]
		p += l
		if m == 0xE1 && len(seg) >= 6 && string(seg[:6]) == "Exif\x00\x00" {
			return ParseTIFF(seg[6:])
		}
	}
	return nil, ErrNoExif
}

type reader struct {
	b  []byte
	bo binary.ByteOrder
}

// ParseTIFF parses a TIFF-structured EXIF block (starting at "II*\0" or "MM\0*").
func ParseTIFF(b []byte) (*Info, error) {
	if len(b) < 8 {
		return nil, ErrBad
	}
	r := reader{b: b}
	switch string(b[:2]) {
	case "II":
		r.bo = binary.LittleEndian
	case "MM":
		r.bo = binary.BigEndian
	default:
		return nil, ErrBad
	}
	if r.bo.Uint16(b[2:]) != 42 {
		return nil, ErrBad
	}
	info := &Info{Orientation: 1}
	var exifOff int64 = -1
	err := r.ifd(int64(r.bo.Uint32(b[4:])), func(tag, typ uint16, count uint32, val []byte) {
		switch tag {
		case tagOrient:
			if v, ok := r.uint(typ, count, val); ok && v >= 1 && v <= 8 {
				info.Orientation = int(v)
			}
		case tagArtist:
			info.Artist = r.str(typ, val)
		case tagMake:
			info.Make = r.str(typ, val)
		case tagModel:
			info.Model = r.str(typ, val)
		case tagDateTime:
			info.DateTime = r.str(typ, val)
		case tagExifIFD:
			if v, ok := r.uint(typ, count, val); ok {
				exifOff = int64(v)
			}
		}
	})
	if err != nil {
		return nil, err
	}
	if exifOff >= 0 { // exactly one hop; a broken SubIFD keeps the IFD0 data
		_ = r.ifd(exifOff, func(tag, typ uint16, count uint32, val []byte) {
			switch tag {
			case tagDTOriginal:
				info.DateTimeOriginal = r.str(typ, val)
			case tagOffsetOrig:
				info.OffsetTimeOriginal = r.str(typ, val)
			case tagBodySerial:
				info.BodySerialNumber = r.str(typ, val)
			}
		})
	}
	return info, nil
}

var typeSize = map[uint16]int64{1: 1, 2: 1, 3: 2, 4: 4, 5: 8, 6: 1, 7: 1, 8: 2, 9: 4, 10: 8, 11: 4, 12: 8}

// ifd walks one IFD (never its next-IFD link) and calls fn with each entry's
// value bytes, already bounds-checked. Unknown types are skipped.
func (r reader) ifd(off int64, fn func(tag, typ uint16, count uint32, val []byte)) error {
	n := int64(len(r.b))
	if off < 8 || off+2 > n {
		return ErrBad
	}
	cnt := int64(r.bo.Uint16(r.b[off:]))
	if cnt > maxEntries {
		return ErrBad
	}
	if off+2+cnt*12 > n {
		return ErrBad
	}
	for i := int64(0); i < cnt; i++ {
		e := r.b[off+2+i*12 : off+2+i*12+12]
		tag := r.bo.Uint16(e[0:])
		typ := r.bo.Uint16(e[2:])
		count := r.bo.Uint32(e[4:])
		sz, ok := typeSize[typ]
		if !ok {
			continue
		}
		total := sz * int64(count) // count <= 2^32, sz <= 8: fits in int64
		var val []byte
		if total <= 4 {
			val = e[8 : 8+total]
		} else {
			vo := int64(r.bo.Uint32(e[8:]))
			if vo+total > n {
				continue
			}
			val = r.b[vo : vo+total]
		}
		fn(tag, typ, count, val)
	}
	return nil
}

func (r reader) uint(typ uint16, count uint32, val []byte) (uint32, bool) {
	if count < 1 {
		return 0, false
	}
	switch typ {
	case typeShort:
		if len(val) >= 2 {
			return uint32(r.bo.Uint16(val)), true
		}
	case typeLong:
		if len(val) >= 4 {
			return r.bo.Uint32(val), true
		}
	}
	return 0, false
}

func (r reader) str(typ uint16, val []byte) string {
	if typ != typeASCII && typ != 7 && typ != 1 { // ASCII, UNDEFINED, BYTE
		return ""
	}
	if i := strings.IndexByte(string(val), 0); i >= 0 {
		val = val[:i]
	}
	return Clean(string(val))
}

// Clean makes an EXIF string safe to store: valid UTF-8, no control
// characters, trimmed, at most MaxString bytes (cut on a rune boundary).
func Clean(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if len(s) > MaxString {
		cut := MaxString
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = strings.TrimSpace(s[:cut])
	}
	return s
}

// TakenAt returns the capture time: DateTimeOriginal (or DateTime when it is
// missing), in the zone from OffsetTimeOriginal if valid, else in loc.
// ok is false when no usable date is present (e.g. "0000:00:00 00:00:00").
func (i *Info) TakenAt(loc *time.Location) (t time.Time, ok bool) {
	s := i.DateTimeOriginal
	if s == "" {
		s = i.DateTime
	}
	if len(s) < 19 {
		return time.Time{}, false
	}
	s = s[:19] // some cameras append sub-seconds or junk
	if z, ok := ParseOffset(i.OffsetTimeOriginal); ok {
		loc = z
	}
	t, err := time.ParseInLocation("2006:01:02 15:04:05", s, loc)
	if err != nil || t.Year() < 1900 {
		return time.Time{}, false
	}
	return t, true
}

// ParseOffset parses an EXIF offset like "+07:00" or "-05:30".
func ParseOffset(s string) (*time.Location, bool) {
	if len(s) != 6 || (s[0] != '+' && s[0] != '-') || s[3] != ':' {
		return nil, false
	}
	d := func(c byte) (int, bool) { return int(c - '0'), c >= '0' && c <= '9' }
	h1, a := d(s[1])
	h2, b := d(s[2])
	m1, c := d(s[4])
	m2, e := d(s[5])
	if !a || !b || !c || !e {
		return nil, false
	}
	h, m := h1*10+h2, m1*10+m2
	if h > 14 || m > 59 {
		return nil, false
	}
	sec := (h*60 + m) * 60
	if s[0] == '-' {
		sec = -sec
	}
	return time.FixedZone(s, sec), true
}
