package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/achinhchin/OpenCOM-Photos/internal/db"
)

func testServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "photos.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return &Server{Cfg: Config{DataDir: dir}, DB: d}
}

// testJPEG encodes a w×h image (left half red, right half blue, plus seed in
// the green channel so each call can give different bytes) and, if app1 is
// non-nil, inserts it as an APP1 Exif segment right after SOI.
func testJPEG(t *testing.T, w, h int, seed uint8, app1 []byte) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{255, seed, 0, 255}
			if x >= w/2 {
				c = color.RGBA{0, seed, 255, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	out := b.Bytes()
	if app1 == nil {
		return out
	}
	seg := append([]byte("Exif\x00\x00"), app1...)
	res := []byte{0xFF, 0xD8, 0xFF, 0xE1, byte((len(seg) + 2) >> 8), byte(len(seg) + 2)}
	res = append(res, seg...)
	return append(res, out[2:]...)
}

// exifTIFF hand-writes a big-endian TIFF block: IFD0 with Orientation, Make,
// Model, Artist and an Exif pointer; SubIFD with DateTimeOriginal and
// BodySerialNumber. Strings longer than 4 bytes are stored after each IFD.
func exifTIFF(orientation uint16, mk, model, artist, dto, serial string) []byte {
	bo := binary.BigEndian
	type ent struct {
		tag, typ uint16
		val      []byte
	}
	str := func(s string) []byte { return append([]byte(s), 0) }
	sh := make([]byte, 2)
	bo.PutUint16(sh, orientation)
	ptr := make([]byte, 4)
	ifd0 := []ent{{0x010F, 2, str(mk)}, {0x0110, 2, str(model)}, {0x0112, 3, sh}, {0x013B, 2, str(artist)}, {0x8769, 4, ptr}}
	sub := []ent{{0x9003, 2, str(dto)}, {0xA431, 2, str(serial)}}
	out := []byte{'M', 'M', 0, 42, 0, 0, 0, 8}
	write := func(es []ent) {
		start := len(out)
		hdr := make([]byte, 2+12*len(es)+4)
		bo.PutUint16(hdr, uint16(len(es)))
		dataOff := start + len(hdr)
		var data []byte
		for i, e := range es {
			p := hdr[2+12*i:]
			bo.PutUint16(p, e.tag)
			bo.PutUint16(p[2:], e.typ)
			n := len(e.val)
			if e.typ == 3 {
				n /= 2
			} else if e.typ == 4 {
				n /= 4
			}
			bo.PutUint32(p[4:], uint32(n))
			if len(e.val) <= 4 {
				copy(p[8:], e.val)
			} else {
				bo.PutUint32(p[8:], uint32(dataOff+len(data)))
				data = append(data, e.val...)
			}
		}
		out = append(out, hdr...)
		out = append(out, data...)
	}
	// The SubIFD starts right after IFD0 and its data.
	size0 := 2 + 12*len(ifd0) + 4
	for _, e := range ifd0 {
		if len(e.val) > 4 {
			size0 += len(e.val)
		}
	}
	bo.PutUint32(ptr, uint32(8+size0))
	write(ifd0)
	write(sub)
	return out
}

func TestIngestExifOrientation(t *testing.T) {
	s := testServer(t)
	if _, err := s.DB.Exec(`INSERT INTO time_shifts (camera, seconds) VALUES ('Canon EOS R6 #0123', 90)`); err != nil {
		t.Fatal(err)
	}
	data := testJPEG(t, 2000, 1000, 1, exifTIFF(6, "Canon", "EOS R6", "Jane Doe", "2026:12:12 10:15:30", "0123"))
	id, dup, err := s.Ingest(context.Background(), bytes.NewReader(data), "../../etc/passwd")
	if err != nil || dup || !ValidID(id) {
		t.Fatalf("ingest: %q %v %v", id, dup, err)
	}
	var (
		file, name, artist, camera, status, event string
		taken                                     sql.NullInt64
		w, h, n, floor, faces                     int
	)
	err = s.DB.QueryRow(`SELECT file, orig_name, exif_artist, camera, status, event, taken_at, width, height, bytes, floor, faces_done FROM photos WHERE id = ?`, id).
		Scan(&file, &name, &artist, &camera, &status, &event, &taken, &w, &h, &n, &floor, &faces)
	if err != nil {
		t.Fatal(err)
	}
	wantTaken := time.Date(2026, 12, 12, 3, 15, 30+90, 0, time.UTC).Unix()
	if file != "photos/"+id+".jpg" || name != "../../etc/passwd" || artist != "Jane Doe" || camera != "Canon EOS R6 #0123" ||
		status != "published" || event != "" || !taken.Valid || taken.Int64 != wantTaken ||
		w != 1000 || h != 2000 || n != len(data) || floor != 0 || faces != 0 {
		t.Fatalf("row: %s %q %q %q %s %q %v %dx%d %d %d %d", file, name, artist, camera, status, event, taken, w, h, n, floor, faces)
	}
	orig, err := os.ReadFile(s.OriginalPath(id))
	if err != nil || !bytes.Equal(orig, data) {
		t.Fatalf("original changed: %v", err)
	}
	for _, c := range []struct{ size, w, h int }{{1600, 800, 1600}, {400, 200, 400}} {
		p := s.ThumbPath(id, c.size)
		st, err := os.Stat(p)
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("thumb %d: %v %v", c.size, st, err)
		}
		f, _ := os.Open(p)
		img, err := jpeg.Decode(f)
		f.Close()
		if err != nil || img.Bounds().Dx() != c.w || img.Bounds().Dy() != c.h {
			t.Fatalf("thumb %d: %v %v", c.size, img.Bounds(), err)
		}
		// Orientation 6: the stored left (red) half becomes the top.
		r, _, b, _ := img.At(c.w/2, c.h/4).RGBA()
		r2, _, b2, _ := img.At(c.w/2, 3*c.h/4).RGBA()
		if r < b || b2 < r2 {
			t.Errorf("thumb %d not rotated: top r=%d b=%d bottom r=%d b=%d", c.size, r, b, r2, b2)
		}
	}
	if st, _ := os.Stat(s.OriginalPath(id)); st.Mode().Perm() != 0o600 {
		t.Errorf("original mode %v", st.Mode())
	}
	select {
	case <-faceKick:
	default:
		t.Error("face queue not kicked")
	}

	// Same bytes again: duplicate, same id, nothing new on disk.
	id2, dup, err := s.Ingest(context.Background(), bytes.NewReader(data), "copy.jpg")
	if err != nil || !dup || id2 != id {
		t.Fatalf("dup: %q %v %v", id2, dup, err)
	}
	if ents, _ := os.ReadDir(filepath.Join(s.Cfg.DataDir, "photos")); len(ents) != 1 {
		t.Fatalf("photos dir has %d files", len(ents))
	}
}

func TestIngestNoExif(t *testing.T) {
	s := testServer(t)
	id, _, err := s.Ingest(context.Background(), bytes.NewReader(testJPEG(t, 300, 200, 2, nil)), "a.jpg")
	if err != nil {
		t.Fatal(err)
	}
	var taken sql.NullInt64
	var w, h int
	var camera string
	s.DB.QueryRow(`SELECT taken_at, width, height, camera FROM photos WHERE id = ?`, id).Scan(&taken, &w, &h, &camera)
	if taken.Valid || w != 300 || h != 200 || camera != "" {
		t.Fatalf("got %v %dx%d %q", taken, w, h, camera)
	}
}

func TestIngestRejects(t *testing.T) {
	s := testServer(t)
	cases := map[string][]byte{
		"png":       []byte("\x89PNG\r\n\x1a\n0000000000"),
		"truncated": testJPEG(t, 100, 100, 3, nil)[:20],
		"empty":     {},
	}
	for name, b := range cases {
		if _, _, err := s.Ingest(context.Background(), bytes.NewReader(b), name); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	old := MaxUploadBytes
	MaxUploadBytes = 1000
	defer func() { MaxUploadBytes = old }()
	if _, _, err := s.Ingest(context.Background(), bytes.NewReader(testJPEG(t, 300, 300, 4, nil)), "big.jpg"); !errors.Is(err, ErrTooBig) {
		t.Errorf("big: %v", err)
	}
	var n int
	s.DB.QueryRow(`SELECT COUNT(*) FROM photos`).Scan(&n)
	ents, _ := os.ReadDir(filepath.Join(s.Cfg.DataDir, "photos"))
	if n != 0 || len(ents) != 0 {
		t.Fatalf("rows %d files %d", n, len(ents))
	}
}

func TestDeletePhoto(t *testing.T) {
	s := testServer(t)
	s.Faces = &FaceIndex{}
	id, _, err := s.Ingest(context.Background(), bytes.NewReader(testJPEG(t, 300, 200, 5, nil)), "a.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO faces (photo_id, x, y, w, h, score, emb) VALUES (?, 0, 0, 1, 1, 0.9, ?)`, id, EncodeEmb(make([]float32, EmbDim))); err != nil {
		t.Fatal(err)
	}
	if err := s.DeletePhoto(id); err != nil {
		t.Fatal(err)
	}
	var n int
	s.DB.QueryRow(`SELECT (SELECT COUNT(*) FROM photos) + (SELECT COUNT(*) FROM faces)`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d rows left", n)
	}
	for _, p := range []string{s.OriginalPath(id), s.ThumbPath(id, 400), s.ThumbPath(id, 1600)} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still there", filepath.Base(p))
		}
	}
	if err := s.DeletePhoto(id); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("second delete: %v", err)
	}
	if err := s.DeletePhoto("../photos.db"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("bad id: %v", err)
	}
}

// fakeWorker serves /embed on a Unix socket with the given handler.
func fakeWorker(t *testing.T, h http.HandlerFunc) *FaceClient {
	t.Helper()
	dir, err := os.MkdirTemp("", "ocp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "w.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return NewFaceClient(sock)
}

func TestFaceQueue(t *testing.T) {
	s := testServer(t)
	s.Faces = &FaceIndex{}
	emb := make([]float32, EmbDim)
	emb[0] = 1
	emb64 := base64.StdEncoding.EncodeToString(EncodeEmb(emb))
	mode := "ok"
	s.Face = fakeWorker(t, func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "ok":
			fmt.Fprintf(w, `{"width":200,"height":300,"faces":[{"box":[0.1,0.2,0.3,0.4],"score":0.9,"emb":%q}]}`, emb64)
		default:
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"cannot decode"}`)
		}
	})
	ctx := context.Background()
	a, _, err := s.Ingest(ctx, bytes.NewReader(testJPEG(t, 300, 200, 6, nil)), "a.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if wait, err := s.indexNext(ctx); wait != 0 || err != nil {
		t.Fatalf("index a: %v %v", wait, err)
	}
	var done int
	var x, y, fw, fh, score float64
	s.DB.QueryRow(`SELECT faces_done FROM photos WHERE id = ?`, a).Scan(&done)
	s.DB.QueryRow(`SELECT x, y, w, h, score FROM faces WHERE photo_id = ?`, a).Scan(&x, &y, &fw, &fh, &score)
	if done != 1 || x != 0.1 || y != 0.2 || fw != 0.3 || fh != 0.4 || score != 0.9 || s.Faces.Len() != 1 {
		t.Fatalf("after index: done=%d box=%v,%v,%v,%v score=%v len=%d", done, x, y, fw, fh, score, s.Faces.Len())
	}
	if m := s.Faces.Search(emb, 0.5, 10); len(m) != 1 || m[0].PhotoID != a {
		t.Fatalf("search: %v", m)
	}

	// Worker rejects the image: marked failed, queue moves on.
	mode = "bad"
	b, _, _ := s.Ingest(ctx, bytes.NewReader(testJPEG(t, 300, 200, 7, nil)), "b.jpg")
	if _, err := s.indexNext(ctx); err == nil {
		t.Fatal("want error for failed photo")
	}
	s.DB.QueryRow(`SELECT faces_done FROM photos WHERE id = ?`, b).Scan(&done)
	if done != -1 {
		t.Fatalf("b faces_done = %d", done)
	}

	// Queue empty: wait the idle time.
	if wait, err := s.indexNext(ctx); wait != faceIdle || err != nil {
		t.Fatalf("empty: %v %v", wait, err)
	}

	// Worker down: photo stays queued.
	c, _, _ := s.Ingest(ctx, bytes.NewReader(testJPEG(t, 300, 200, 8, nil)), "c.jpg")
	s.Face = NewFaceClient(filepath.Join(t.TempDir(), "missing.sock"))
	if wait, err := s.indexNext(ctx); wait != faceRetry || err != nil {
		t.Fatalf("down: %v %v", wait, err)
	}
	s.DB.QueryRow(`SELECT faces_done FROM photos WHERE id = ?`, c).Scan(&done)
	if done != 0 {
		t.Fatalf("c faces_done = %d", done)
	}
}

func TestValidID(t *testing.T) {
	for i := 0; i < 100; i++ {
		if id := NewID(); !ValidID(id) {
			t.Fatalf("NewID %q not valid", id)
		}
	}
	for _, id := range []string{"", "../../etc/passwd", "ABCDEFGHIJKLMNOP", "abcdefghijklmno1", "abcdefghijklmnop/"} {
		if ValidID(id) {
			t.Errorf("%q valid", id)
		}
	}
}
