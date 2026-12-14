package exif

import (
	"encoding/binary"
	"testing"
	"time"
)

type entry struct {
	tag, typ uint16
	val      []byte // raw value bytes (count derived from type size)
}

func ascii(s string) []byte { return append([]byte(s), 0) }

// buildTIFF writes IFD0 (with an Exif pointer when sub is non-empty) and a SubIFD.
func buildTIFF(bo binary.ByteOrder, ifd0, sub []entry) []byte {
	b := make([]byte, 8)
	if bo == binary.LittleEndian {
		copy(b, "II")
	} else {
		copy(b, "MM")
	}
	bo.PutUint16(b[2:], 42)
	bo.PutUint32(b[4:], 8)
	if len(sub) > 0 {
		ifd0 = append(ifd0, entry{tagExifIFD, typeLong, make([]byte, 4)})
	}
	size := func(es []entry) int { return 2 + 12*len(es) + 4 }
	ifd0Len := size(ifd0)
	data0 := 8 + ifd0Len
	extra0 := 0
	for _, e := range ifd0 {
		if len(e.val) > 4 {
			extra0 += len(e.val)
		}
	}
	subOff := data0 + extra0
	if len(sub) > 0 {
		bo.PutUint32(ifd0[len(ifd0)-1].val, uint32(subOff))
	}
	write := func(es []entry, off int) {
		hdr := make([]byte, size(es))
		bo.PutUint16(hdr, uint16(len(es)))
		dataOff := off + len(hdr)
		var data []byte
		for i, e := range es {
			p := hdr[2+i*12:]
			bo.PutUint16(p[0:], e.tag)
			bo.PutUint16(p[2:], e.typ)
			bo.PutUint32(p[4:], uint32(int64(len(e.val))/typeSize[e.typ]))
			if len(e.val) <= 4 {
				copy(p[8:], e.val)
			} else {
				bo.PutUint32(p[8:], uint32(dataOff+len(data)))
				data = append(data, e.val...)
			}
		}
		b = append(b, hdr...)
		b = append(b, data...)
	}
	write(ifd0, 8)
	if len(sub) > 0 {
		write(sub, subOff)
	}
	return b
}

func short(bo binary.ByteOrder, v uint16) []byte {
	b := make([]byte, 2)
	bo.PutUint16(b, v)
	return b
}

func wrapJPEG(tiff []byte) []byte {
	seg := append([]byte("Exif\x00\x00"), tiff...)
	out := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 4, 'J', 'F'} // a dummy APP0 first
	out = append(out, 0xFF, 0xE1, byte((len(seg)+2)>>8), byte(len(seg)+2))
	out = append(out, seg...)
	return append(out, 0xFF, 0xDA, 0, 2, 0xFF, 0xD9)
}

func sample(bo binary.ByteOrder) []byte {
	return buildTIFF(bo,
		[]entry{
			{tagMake, typeASCII, ascii("Canon")},
			{tagModel, typeASCII, ascii("EOS R6")},
			{tagOrient, typeShort, short(bo, 6)},
			{tagDateTime, typeASCII, ascii("2026:12:12 09:00:00")},
			{tagArtist, typeASCII, ascii("  Jane\x01 Doe ")},
		},
		[]entry{
			{tagDTOriginal, typeASCII, ascii("2026:12:12 10:15:30")},
			{tagOffsetOrig, typeASCII, ascii("+07:00")},
			{tagBodySerial, typeASCII, ascii("0123")},
		})
}

func TestParseBothByteOrders(t *testing.T) {
	for _, bo := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		info, err := Parse(wrapJPEG(sample(bo)))
		if err != nil {
			t.Fatalf("%v: %v", bo, err)
		}
		want := Info{
			DateTimeOriginal: "2026:12:12 10:15:30", DateTime: "2026:12:12 09:00:00",
			OffsetTimeOriginal: "+07:00", Orientation: 6, Artist: "Jane Doe",
			Make: "Canon", Model: "EOS R6", BodySerialNumber: "0123",
		}
		if *info != want {
			t.Errorf("%v: got %+v want %+v", bo, *info, want)
		}
		tm, ok := info.TakenAt(time.UTC)
		if !ok || tm.Unix() != time.Date(2026, 12, 12, 3, 15, 30, 0, time.UTC).Unix() {
			t.Errorf("TakenAt = %v %v", tm, ok)
		}
	}
}

func TestShortInlineString(t *testing.T) {
	bo := binary.LittleEndian
	info, err := ParseTIFF(buildTIFF(bo, []entry{{tagMake, typeASCII, ascii("Abc")}}, nil))
	if err != nil || info.Make != "Abc" || info.Orientation != 1 {
		t.Fatalf("got %+v %v", info, err)
	}
}

func TestTakenAtFallbacks(t *testing.T) {
	bkk := time.FixedZone("BKK", 7*3600)
	cases := []struct {
		in   Info
		ok   bool
		unix int64
	}{
		{Info{DateTime: "2026:12:12 09:00:00"}, true, time.Date(2026, 12, 12, 2, 0, 0, 0, time.UTC).Unix()},
		{Info{DateTimeOriginal: "2026:12:12 09:00:00", OffsetTimeOriginal: "+09:00"}, true, time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC).Unix()},
		{Info{DateTimeOriginal: "2026:12:12 09:00:00", OffsetTimeOriginal: "junk"}, true, time.Date(2026, 12, 12, 2, 0, 0, 0, time.UTC).Unix()},
		{Info{DateTimeOriginal: "0000:00:00 00:00:00"}, false, 0},
		{Info{DateTimeOriginal: "    :  :     :  :  "}, false, 0},
		{Info{}, false, 0},
	}
	for i, c := range cases {
		tm, ok := c.in.TakenAt(bkk)
		if ok != c.ok || (ok && tm.Unix() != c.unix) {
			t.Errorf("case %d: got %v %v", i, tm, ok)
		}
	}
}

func TestMalformed(t *testing.T) {
	bad := [][]byte{
		nil, {0xFF}, {0xFF, 0xD8}, {0xFF, 0xD8, 0xFF, 0xE1, 0xFF, 0xFF},
		{0x89, 'P', 'N', 'G'},
		wrapJPEG([]byte("II*\x00\xff\xff\xff\xff")),
		wrapJPEG([]byte("MM\x00*\x00\x00\x00\x08\xff\xff")),
	}
	for i, b := range bad {
		if _, err := Parse(b); err == nil {
			t.Errorf("case %d: want error", i)
		}
	}
	// Truncate a valid file at every length: must never panic.
	full := wrapJPEG(sample(binary.BigEndian))
	for n := range full {
		Parse(full[:n])
	}
}

func TestBadOrientationIgnored(t *testing.T) {
	bo := binary.BigEndian
	info, err := ParseTIFF(buildTIFF(bo, []entry{{tagOrient, typeShort, short(bo, 9)}}, nil))
	if err != nil || info.Orientation != 1 {
		t.Fatalf("got %+v %v", info, err)
	}
}

func TestClean(t *testing.T) {
	long := ""
	for i := 0; i < 100; i++ {
		long += "ก" // 3 bytes each
	}
	c := Clean(long)
	if len(c) > MaxString || !isValid(c) {
		t.Fatalf("bad clean: %d", len(c))
	}
	if Clean("\xff a\x00b\n ") != "ab" {
		t.Fatalf("got %q", Clean("\xff a\x00b\n "))
	}
}

func isValid(s string) bool {
	for _, r := range s {
		if r == 0xFFFD {
			return false
		}
	}
	return true
}

func FuzzParse(f *testing.F) {
	f.Add(wrapJPEG(sample(binary.LittleEndian)))
	f.Add(wrapJPEG(sample(binary.BigEndian)))
	f.Add([]byte{0xFF, 0xD8, 0xFF, 0xD9})
	f.Fuzz(func(t *testing.T, b []byte) {
		info, err := Parse(b)
		if err == nil {
			if info.Orientation < 1 || info.Orientation > 8 {
				t.Fatalf("orientation %d", info.Orientation)
			}
			for _, s := range []string{info.Artist, info.Make, info.Model, info.DateTime, info.DateTimeOriginal, info.OffsetTimeOriginal, info.BodySerialNumber} {
				if len(s) > MaxString {
					t.Fatalf("string too long")
				}
			}
			info.TakenAt(time.UTC)
		}
		if len(b) > 10 {
			ParseTIFF(b[10:])
		}
	})
}
