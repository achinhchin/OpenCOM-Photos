package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"image/jpeg"
	"io"
	"io/fs"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/achinhchin/OpenCOM-Photos/web"
)

// findUnit returns a unit 512-d vector with cosine c to e0 (c on axis 0, the rest on axis 1).
func findUnit(c float64) []float32 {
	v := make([]float32, EmbDim)
	v[0] = float32(c)
	v[1] = float32(math.Sqrt(1 - c*c))
	return v
}

func findFaceJSON(box [4]float64, emb []float32) string {
	return fmt.Sprintf(`{"box":[%g,%g,%g,%g],"score":0.9,"emb":%q}`, box[0], box[1], box[2], box[3],
		base64.StdEncoding.EncodeToString(EncodeEmb(emb)))
}

type findWorker struct {
	faces  []string // canned faces JSON
	gotW   int      // size of the last JPEG received
	gotH   int
	gotMax string
}

type findEnv struct {
	s       *Server
	h       http.Handler
	w       *findWorker
	a, b, c string // a: cos 1.0, b: cos 0.6, c: cos 0.3 to the query
	hidden  string // cos 1.0 but hidden after the index was loaded
	snap    map[string]int64
	tmp     string
}

func newFindEnv(t *testing.T) *findEnv {
	t.Helper()
	findLimiter = NewRateLimiter(10, time.Minute)
	s := testServer(t)
	tmpl, err := template.New("").Funcs(TemplateFuncs).ParseFS(web.Templates, "*.html", "*/*.html")
	if err != nil {
		t.Fatal(err)
	}
	s.Tmpl, s.Static = tmpl, web.Static
	s.Cfg.MatchThreshold = 0.45
	e := &findEnv{s: s, w: &findWorker{}}
	s.Face = fakeWorker(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if cfg, err := jpeg.DecodeConfig(bytes.NewReader(b)); err == nil {
			e.w.gotW, e.w.gotH = cfg.Width, cfg.Height
		}
		e.w.gotMax = r.URL.Query().Get("max_side")
		fmt.Fprintf(w, `{"width":%d,"height":%d,"faces":[%s]}`, e.w.gotW, e.w.gotH, strings.Join(e.w.faces, ","))
	})

	ctx := context.Background()
	seed := uint8(10)
	add := func(c float64) string {
		seed++
		id, _, err := s.Ingest(ctx, bytes.NewReader(testJPEG(t, 120, 80, seed, nil)), "x.jpg")
		if err != nil {
			t.Fatal(err)
		}
		// one unrelated face plus the face that matters
		for _, emb := range [][]float32{findUnit(0), findUnit(c)} {
			if _, err := s.DB.Exec(`INSERT INTO faces (photo_id, x, y, w, h, score, emb) VALUES (?, 0, 0, 0.1, 0.1, 0.9, ?)`, id, EncodeEmb(emb)); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	e.a, e.b, e.c, e.hidden = add(1), add(0.6), add(0.3), add(1)
	if s.Faces, err = LoadFaceIndex(s.DB); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE photos SET status = 'hidden' WHERE id = ?`, e.hidden); err != nil {
		t.Fatal(err)
	}
	e.h = s.Routes()
	e.snap = findSnapshot(t, s.Cfg.DataDir)
	// A multipart spill to disk would land in TMPDIR: point it at an empty dir.
	e.tmp = t.TempDir()
	t.Setenv("TMPDIR", e.tmp)
	return e
}

// findSnapshot lists files (name → size) under dir, without SQLite's WAL sidecars.
func findSnapshot(t *testing.T, dir string) map[string]int64 {
	t.Helper()
	m := map[string]int64{}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(p, "-wal") || strings.HasSuffix(p, "-shm") {
			return err
		}
		st, _ := d.Info()
		m[p] = st.Size()
		return nil
	})
	return m
}

func (e *findEnv) checkNothingWritten(t *testing.T) {
	t.Helper()
	after := findSnapshot(t, e.s.Cfg.DataDir)
	if fmt.Sprint(after) != fmt.Sprint(e.snap) {
		t.Errorf("data dir changed:\nbefore %v\nafter  %v", e.snap, after)
	}
	if ents, _ := os.ReadDir(e.tmp); len(ents) != 0 {
		t.Errorf("TMPDIR has %d files", len(ents))
	}
	var n int
	e.s.DB.QueryRow(`SELECT COUNT(*) FROM faces`).Scan(&n)
	if n != 8 {
		t.Errorf("faces rows = %d", n)
	}
}

type findResp struct {
	code  int
	Error string       `json:"error"`
	Faces [][4]float64 `json:"faces"`
	Photo []PhotoJSON  `json:"photos"`
	Thr   float64      `json:"threshold"`
	raw   string
	hdr   http.Header
}

// post sends a multipart body with the given parts (name → value; the
// "selfie" part is sent as a file).
func (e *findEnv) post(t *testing.T, ip, origin string, parts ...[2]string) findResp {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for _, p := range parts {
		if p[0] == "selfie" {
			fw, _ := mw.CreateFormFile("selfie", "selfie.jpg")
			fw.Write([]byte(p[1]))
		} else {
			mw.WriteField(p[0], p[1])
		}
	}
	mw.Close()
	r := httptest.NewRequest("POST", "http://example.test/api/find", &body)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	r.RemoteAddr = "127.0.0.1:5555"
	r.Header.Set("CF-Connecting-IP", ip)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	out := findResp{code: w.Code, raw: w.Body.String(), hdr: w.Header()}
	json.Unmarshal(w.Body.Bytes(), &out)
	return out
}

const findOrigin = "http://example.test"

func (e *findEnv) selfie(t *testing.T) [2]string {
	return [2]string{"selfie", string(testJPEG(t, 200, 300, 99, nil))}
}

func TestFindMatches(t *testing.T) {
	e := newFindEnv(t)
	e.w.faces = []string{findFaceJSON([4]float64{0.2, 0.2, 0.5, 0.5}, findUnit(1))}
	res := e.post(t, "1.1.1.1", findOrigin, e.selfie(t))
	if res.code != 200 {
		t.Fatalf("code %d %s", res.code, res.raw)
	}
	if len(res.Photo) != 2 || res.Photo[0].ID != e.a || res.Photo[1].ID != e.b {
		t.Fatalf("photos %+v (a=%s b=%s)", res.Photo, e.a, e.b)
	}
	if math.Abs(res.Photo[0].Score-1) > 1e-4 || math.Abs(res.Photo[1].Score-0.6) > 1e-4 || res.Thr != 0.45 {
		t.Fatalf("scores %v %v thr %v", res.Photo[0].Score, res.Photo[1].Score, res.Thr)
	}
	if res.Photo[0].Status != "" {
		t.Errorf("status leaked: %q", res.Photo[0].Status)
	}
	if cc := res.hdr.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control %q", cc)
	}
	if e.w.gotMax != "1280" || e.w.gotW != 200 || e.w.gotH != 300 {
		t.Errorf("worker got %dx%d max_side=%q", e.w.gotW, e.w.gotH, e.w.gotMax)
	}

	// Higher threshold drops b; the hidden photo never shows.
	e.s.Cfg.MatchThreshold = 0.7
	res = e.post(t, "1.1.1.1", findOrigin, e.selfie(t))
	if len(res.Photo) != 1 || res.Photo[0].ID != e.a || res.Thr != 0.7 {
		t.Fatalf("thr 0.7: %s", res.raw)
	}

	// No match at all: an empty list, not null.
	e.w.faces = []string{findFaceJSON([4]float64{0.2, 0.2, 0.5, 0.5}, findUnit(-1))}
	res = e.post(t, "1.1.1.1", findOrigin, e.selfie(t))
	if res.code != 200 || !strings.Contains(res.raw, `"photos":[]`) {
		t.Fatalf("no match: %d %s", res.code, res.raw)
	}
	e.checkNothingWritten(t)
}

func TestFindFacePick(t *testing.T) {
	e := newFindEnv(t)
	sf := e.selfie(t)

	e.w.faces = nil
	if res := e.post(t, "2.2.2.2", findOrigin, sf); res.code != 422 || res.Error != "no_face" {
		t.Fatalf("no face: %d %s", res.code, res.raw)
	}

	// Two similar-sized faces: many_faces with boxes in worker order.
	e.w.faces = []string{
		findFaceJSON([4]float64{0.1, 0.1, 0.2, 0.2}, findUnit(0.6)),
		findFaceJSON([4]float64{0.5, 0.5, 0.25, 0.2}, findUnit(1)),
	}
	res := e.post(t, "2.2.2.2", findOrigin, sf)
	if res.code != 422 || res.Error != "many_faces" || len(res.Faces) != 2 || res.Faces[1] != [4]float64{0.5, 0.5, 0.25, 0.2} {
		t.Fatalf("many: %d %s", res.code, res.raw)
	}

	// The user picks face 1 (sent before or after the selfie part).
	for _, parts := range [][][2]string{{{"face", "1"}, sf}, {sf, {"face", "1"}}} {
		res = e.post(t, "2.2.2.2", findOrigin, parts...)
		if res.code != 200 || len(res.Photo) != 2 || res.Photo[0].ID != e.a {
			t.Fatalf("pick 1: %d %s", res.code, res.raw)
		}
	}
	// Face 0's query is findUnit(0.6): cos to b's face = 1.0, to a's = 0.6.
	res = e.post(t, "2.2.2.2", findOrigin, [2]string{"face", "0"}, sf)
	if res.code != 200 || len(res.Photo) == 0 || res.Photo[0].ID != e.b {
		t.Fatalf("pick 0: %d %s", res.code, res.raw)
	}
	for _, bad := range []string{"2", "-1", "x", "999"} {
		if res = e.post(t, "2.2.2.3", findOrigin, [2]string{"face", bad}, sf); res.code == 200 {
			t.Errorf("face=%s accepted", bad)
		}
	}

	// Largest-face rule: one face at least 2x the area of the next wins.
	e.w.faces = []string{
		findFaceJSON([4]float64{0.1, 0.1, 0.1, 0.1}, findUnit(-1)),
		findFaceJSON([4]float64{0.4, 0.4, 0.3, 0.3}, findUnit(1)),
		findFaceJSON([4]float64{0.8, 0.8, 0.15, 0.15}, findUnit(-1)),
	}
	res = e.post(t, "2.2.2.4", findOrigin, sf)
	if res.code != 200 || len(res.Photo) != 2 || res.Photo[0].ID != e.a {
		t.Fatalf("largest: %d %s", res.code, res.raw)
	}
	e.checkNothingWritten(t)
}

func TestPickFace(t *testing.T) {
	f := func(w, h float64) Face { return Face{Box: [4]float64{0, 0, w, h}} }
	cases := []struct {
		faces []Face
		ix    int
		want  int // index into faces, or -1 for an error
	}{
		{nil, -1, -1},
		{[]Face{f(0.1, 0.1)}, -1, 0},
		{[]Face{f(0.1, 0.1), f(0.2, 0.2)}, -1, 1},                // 4x
		{[]Face{f(0.2, 0.1), f(0.1, 0.1)}, -1, 0},                // exactly 2x
		{[]Face{f(0.19, 0.1), f(0.1, 0.1)}, -1, -1},              // 1.9x
		{[]Face{f(0.1, 0.1), f(0.3, 0.3), f(0.2, 0.25)}, -1, -1}, // 0.09 vs 0.05
		{[]Face{f(0.1, 0.1), f(0.3, 0.3)}, 0, 0},
		{[]Face{f(0.1, 0.1)}, 1, -1},
	}
	for i, c := range cases {
		got, code := pickFace(c.faces, c.ix)
		switch {
		case c.want < 0 && code == "":
			t.Errorf("%d: want error", i)
		case c.want >= 0 && (code != "" || got != &c.faces[c.want]):
			t.Errorf("%d: got %v %q, want %d", i, got, code, c.want)
		}
	}
}

func TestFindRejects(t *testing.T) {
	e := newFindEnv(t)
	e.w.faces = []string{findFaceJSON([4]float64{0.2, 0.2, 0.5, 0.5}, findUnit(1))}
	sf := e.selfie(t)

	if res := e.post(t, "3.3.3.1", "", sf); res.code != 403 {
		t.Errorf("no origin: %d", res.code)
	}
	if res := e.post(t, "3.3.3.1", "https://evil.test", sf); res.code != 403 {
		t.Errorf("bad origin: %d", res.code)
	}
	if res := e.post(t, "3.3.3.2", findOrigin, [2]string{"selfie", "\x89PNG\r\n\x1a\n00000000"}); res.code != 400 || res.Error != "not_jpeg" {
		t.Errorf("png: %d %s", res.code, res.raw)
	}
	if res := e.post(t, "3.3.3.2", findOrigin, [2]string{"selfie", string(testJPEG(t, 50, 50, 1, nil)[:30])}); res.code != 400 {
		t.Errorf("truncated: %d %s", res.code, res.raw)
	}
	if res := e.post(t, "3.3.3.2", findOrigin, [2]string{"other", "x"}); res.code != 400 {
		t.Errorf("no selfie: %d %s", res.code, res.raw)
	}
	big := "\xff\xd8\xff" + strings.Repeat("x", 9<<20)
	if res := e.post(t, "3.3.3.3", findOrigin, [2]string{"selfie", big}); res.code != 413 || res.Error != "too_large" {
		t.Errorf("big: %d %s", res.code, res.raw)
	}

	// Not multipart at all.
	r := httptest.NewRequest("POST", "http://example.test/api/find", strings.NewReader("x"))
	r.Header.Set("Origin", findOrigin)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	if w.Code != 400 {
		t.Errorf("not multipart: %d", w.Code)
	}

	// Rate limit: 10 per minute per IP, then 429.
	for i := 0; i < 10; i++ {
		if res := e.post(t, "9.9.9.9", findOrigin, sf); res.code != 200 {
			t.Fatalf("hit %d: %d", i, res.code)
		}
	}
	if res := e.post(t, "9.9.9.9", findOrigin, sf); res.code != 429 || res.Error != "rate_limit" {
		t.Errorf("11th: %d %s", res.code, res.raw)
	}
	if res := e.post(t, "9.9.9.8", findOrigin, sf); res.code != 200 {
		t.Errorf("other IP: %d", res.code)
	}

	// Worker down.
	e.s.Face = NewFaceClient(filepath.Join(t.TempDir(), "missing.sock"))
	if res := e.post(t, "3.3.3.4", findOrigin, sf); res.code != 503 || res.Error != "busy" {
		t.Errorf("down: %d %s", res.code, res.raw)
	}
	e.checkNothingWritten(t)
}

func TestFindDownscale(t *testing.T) {
	e := newFindEnv(t)
	e.w.faces = []string{findFaceJSON([4]float64{0.2, 0.2, 0.5, 0.5}, findUnit(1))}
	// 2000x1000 stored, EXIF orientation 6: upright it is 1000x2000 → 640x1280.
	img := testJPEG(t, 2000, 1000, 5, exifTIFF(6, "A", "B", "", "2026:12:12 10:00:00", ""))
	res := e.post(t, "4.4.4.4", findOrigin, [2]string{"selfie", string(img)})
	if res.code != 200 || e.w.gotW != 640 || e.w.gotH != 1280 {
		t.Fatalf("got %d, worker saw %dx%d", res.code, e.w.gotW, e.w.gotH)
	}
	e.checkNothingWritten(t)
}

func TestFindPage(t *testing.T) {
	e := newFindEnv(t)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, httptest.NewRequest("GET", "/find", nil))
	body := w.Body.String()
	for _, want := range []string{"/static/css/find.css", "/static/js/find.js", `aria-current="page">ค้นหาด้วยใบหน้า`, "your selfie is not stored", `capture="user"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if w.Code != 200 {
		t.Fatalf("code %d", w.Code)
	}
	for _, f := range []string{"css/find.css", "js/find.js"} {
		if _, err := fs.Stat(web.Static, f); err != nil {
			t.Error(err)
		}
	}
}
