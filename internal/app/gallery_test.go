package app

import (
	"encoding/json"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/achinhchin/OpenCOM-Photos/internal/events"
	"github.com/achinhchin/OpenCOM-Photos/internal/imgproc"
	"github.com/achinhchin/OpenCOM-Photos/web"
)

type gPhoto struct {
	id     string
	at     string // "HH:MM" on the event day, "" = unknown
	event  string
	floor  int
	author int64 // 0 = none
	status string
}

// galleryServer builds a server with templates, two authors and the photos
// given, each with small JPEG files on disk.
func galleryServer(t *testing.T, photos []gPhoto) (*Server, http.Handler) {
	t.Helper()
	s := testServer(t)
	tmpl, err := template.New("").Funcs(TemplateFuncs).ParseFS(web.Templates, "*.html", "*/*.html")
	if err != nil {
		t.Fatal(err)
	}
	s.Tmpl = tmpl
	s.Static = web.Static
	for _, d := range []string{"photos", "thumbs"} {
		if err := os.MkdirAll(s.Cfg.DataDir+"/"+d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB.Exec(`INSERT INTO authors(id, name) VALUES (1, 'Alice'), (2, '<b>Bob</b>')`); err != nil {
		t.Fatal(err)
	}
	for i, p := range photos {
		var at any
		if p.at != "" {
			m, _ := parseClock(p.at)
			at = events.Day.Add(time.Duration(m) * time.Minute).Unix()
		}
		var au any
		if p.author != 0 {
			au = p.author
		}
		st := p.status
		if st == "" {
			st = "published"
		}
		_, err := s.DB.Exec(`INSERT INTO photos(id, file, sha256, taken_at, width, height, bytes, event, floor, author_id, status, uploaded_at)
			VALUES (?, ?, ?, ?, 30, 20, 100, ?, ?, ?, ?, 0)`, p.id, "photos/"+p.id+".jpg", p.id, at, p.event, p.floor, au, st)
		if err != nil {
			t.Fatal(err)
		}
		img := testJPEG(t, 30, 20, uint8(i), nil)
		for _, path := range []string{s.OriginalPath(p.id), s.ThumbPath(p.id, imgproc.Small), s.ThumbPath(p.id, imgproc.Large)} {
			if err := os.WriteFile(path, img, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return s, s.Routes()
}

// id makes a ValidID-shaped id from a short tag.
func gid(tag string) string { return (tag + "zzzzzzzzzzzzzzzz")[:16] }

var galleryFixture = []gPhoto{
	{gid("pa"), "09:30", "registration", 1, 1, ""},
	{gid("pb"), "10:15", "workshop1", 5, 1, ""},
	{gid("pc"), "10:15", "workshop1", 5, 2, ""},
	{gid("pd"), "11:45", "workshop2", 5, 0, ""},
	{gid("pe"), "13:30", "stage2", 2, 2, ""},
	{gid("pf"), "", "", 0, 0, ""}, // unknown time, untagged
	{gid("hid"), "10:30", "workshop1", 5, 1, "hidden"},
	{gid("rem"), "10:40", "workshop1", 5, 1, "removed"},
}

func get(t *testing.T, h http.Handler, url string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", url, nil))
	return w
}

func getPage(t *testing.T, h http.Handler, url string) photoPage {
	t.Helper()
	w := get(t, h, url)
	if w.Code != 200 {
		t.Fatalf("%s: status %d", url, w.Code)
	}
	var p photoPage
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatalf("%s: %v", url, err)
	}
	return p
}

func ids(p photoPage) string {
	var out []string
	for _, x := range p.Photos {
		out = append(out, strings.TrimRight(x.ID, "z"))
	}
	return strings.Join(out, ",")
}

func TestAPIPhotosFilters(t *testing.T) {
	_, h := galleryServer(t, galleryFixture)
	cases := []struct {
		url, want string
		total     int
	}{
		{"/api/photos", "pa,pb,pc,pd,pe,pf", 6},
		{"/api/photos?floor=5", "pb,pc,pd", 3},
		{"/api/photos?floor=5&from=10:00&to=11:00", "pb,pc", 2},
		{"/api/photos?floor=5&floor=2", "pb,pc,pd,pe", 4},
		{"/api/photos?from=11:00", "pd,pe", 2}, // unknown time excluded
		{"/api/photos?to=10:15", "pa", 1},      // to is exclusive
		{"/api/photos?event=workshop1&event=stage2", "pb,pc,pe", 3},
		{"/api/photos?author=2", "pc,pe", 2},
		{"/api/photos?author=0", "pd,pf", 2},
		{"/api/photos?author=0&author=1", "pa,pb,pd,pf", 4},
		{"/api/photos?floor=4", "", 0},
		{"/api/photos?id=" + gid("pc") + "&id=" + gid("hid"), "pc", 1},
		{"/api/photos?event=", "pa,pb,pc,pd,pe,pf", 6}, // empty = not set
	}
	for _, c := range cases {
		p := getPage(t, h, c.url)
		if got := ids(p); got != c.want || p.Total != c.total {
			t.Errorf("%s: got %q total %d, want %q total %d", c.url, got, p.Total, c.want, c.total)
		}
	}
	// JSON shape: author name is data, status is not sent.
	w := get(t, h, "/api/photos?author=2&limit=1")
	body := w.Body.String()
	if !strings.Contains(body, `"author":"`+"\\"+`u003cb`) || strings.Contains(body, `"status"`) {
		t.Errorf("unexpected JSON: %s", body)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("content type %q", ct)
	}
}

func TestAPIPhotosPaging(t *testing.T) {
	_, h := galleryServer(t, galleryFixture)
	var got []string
	url := "/api/photos?limit=2"
	for i := 0; i < 10; i++ {
		p := getPage(t, h, url)
		if p.Total != 6 {
			t.Fatalf("total %d", p.Total)
		}
		for _, x := range p.Photos {
			got = append(got, strings.TrimRight(x.ID, "z"))
		}
		if p.Next == "" {
			break
		}
		url = "/api/photos?limit=2&cursor=" + p.Next
	}
	if s := strings.Join(got, ","); s != "pa,pb,pc,pd,pe,pf" {
		t.Fatalf("paged order %s", s)
	}
	// A page boundary inside equal times (p2, p3 both 10:15) and on the NULL tail.
	p := getPage(t, h, "/api/photos?limit=1&cursor="+encodeCursor(PhotoJSON{ID: gid("pb"), TakenAt: events.Day.Add(10*time.Hour + 15*time.Minute).Unix()}))
	if ids(p) != "pc" {
		t.Errorf("after p2: %s", ids(p))
	}
	p = getPage(t, h, "/api/photos?cursor="+encodeCursor(PhotoJSON{ID: gid("pe"), TakenAt: events.Day.Add(13*time.Hour + 30*time.Minute).Unix()}))
	if ids(p) != "pf" || p.Next != "" {
		t.Errorf("after p5: %s next %q", ids(p), p.Next)
	}
	p = getPage(t, h, "/api/photos?cursor="+encodeCursor(PhotoJSON{ID: gid("pf")}))
	if len(p.Photos) != 0 {
		t.Errorf("after the last: %s", ids(p))
	}
}

func TestAPIPhotosBadParams(t *testing.T) {
	_, h := galleryServer(t, galleryFixture)
	for _, q := range []string{
		"floor=3", "floor=x", "floor=05", "floor=1%3BDROP",
		"event=nope", "event=Stage1",
		"author=-1", "author=a", "author=01",
		"from=9:00", "from=24:00", "from=12:60", "to=ab:cd", "from=12:00&to=11:00", "from=12:00&to=12:00",
		"limit=0", "limit=201", "limit=x",
		"cursor=!!", "cursor=" + "eHh4", "cursor=" + encodeCursor(PhotoJSON{ID: "short"}),
		"id=../../etc/passwd",
	} {
		if w := get(t, h, "/api/photos?"+q); w.Code != 400 {
			t.Errorf("%s: status %d, want 400", q, w.Code)
		}
	}
}

func TestPhotoFiles(t *testing.T) {
	_, h := galleryServer(t, galleryFixture)
	for _, f := range []string{"400.jpg", "1600.jpg"} {
		w := get(t, h, "/p/"+gid("pa")+"/"+f)
		if w.Code != 200 {
			t.Fatalf("%s: %d", f, w.Code)
		}
		hd := w.Header()
		if hd.Get("Content-Type") != "image/jpeg" || hd.Get("Cache-Control") != "public, max-age=604800, immutable" || hd.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s headers: %v", f, hd)
		}
	}
	w := get(t, h, "/p/"+gid("pb")+"/original")
	if w.Code != 200 {
		t.Fatalf("original: %d", w.Code)
	}
	want := `attachment; filename="OpenCom2026-1015-` + gid("pb") + `.jpg"`
	if cd := w.Header().Get("Content-Disposition"); cd != want {
		t.Errorf("disposition %q, want %q", cd, want)
	}
	if w.Header().Get("Content-Type") != "image/jpeg" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("original headers: %v", w.Header())
	}
	b, _ := io.ReadAll(w.Body)
	if len(b) < 2 || b[0] != 0xFF || b[1] != 0xD8 {
		t.Errorf("original is not the JPEG")
	}
	w = get(t, h, "/p/"+gid("pf")+"/original")
	if cd := w.Header().Get("Content-Disposition"); cd != `attachment; filename="OpenCom2026-`+gid("pf")+`.jpg"` {
		t.Errorf("unknown-time disposition %q", cd)
	}

	// Hidden, removed, unknown and malformed ids: 404 everywhere.
	for _, id := range []string{gid("hid"), gid("rem"), gid("zz"), "ABC", "..%2F..%2Fphotos.db"} {
		for _, f := range []string{"400.jpg", "1600.jpg", "original"} {
			if w := get(t, h, "/p/"+id+"/"+f); w.Code != 404 {
				t.Errorf("%s/%s: %d, want 404", id, f, w.Code)
			}
		}
	}
	// Hidden photos never show in the API.
	for _, u := range []string{"/api/photos", "/api/photos?event=workshop1", "/api/photos?id=" + gid("hid") + "&id=" + gid("rem")} {
		if p := getPage(t, h, u); strings.Contains(ids(p), "hid") || strings.Contains(ids(p), "rem") {
			t.Errorf("%s leaks hidden: %s", u, ids(p))
		}
	}
}

func TestFacets(t *testing.T) {
	s, h := galleryServer(t, galleryFixture)
	w := get(t, h, "/api/facets")
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	var f facets
	if err := json.Unmarshal(w.Body.Bytes(), &f); err != nil {
		t.Fatal(err)
	}
	if f.Total != 6 {
		t.Errorf("total %d", f.Total)
	}
	floors := map[int]int{}
	for _, x := range f.Floors {
		floors[x.Floor] = x.Count
	}
	if len(f.Floors) != 4 || floors[1] != 1 || floors[2] != 1 || floors[4] != 0 || floors[5] != 3 {
		t.Errorf("floors %+v", f.Floors)
	}
	evs := map[string]int{}
	for _, e := range f.Events {
		evs[e.ID] = e.Count
	}
	if len(f.Events) != len(events.All) || evs["workshop1"] != 2 || evs["stage2"] != 1 || evs["qa"] != 0 {
		t.Errorf("events %+v", f.Events)
	}
	au := map[int64]int{}
	for _, a := range f.Authors {
		au[a.ID] = a.Count
	}
	if au[1] != 2 || au[2] != 2 || au[0] != 2 {
		t.Errorf("authors %+v", f.Authors)
	}
	if len(f.Hist) != 57 || f.Hist[0].T != "08:00" || f.Hist[56].T != "17:20" {
		t.Errorf("hist shape %d %v", len(f.Hist), f.Hist[0])
	}
	hist := map[string]int{}
	sum := 0
	for _, b := range f.Hist {
		hist[b.T] = b.Count
		sum += b.Count
	}
	if hist["10:10"] != 2 || hist["09:30"] != 1 || sum != 5 {
		t.Errorf("hist %v", hist)
	}

	// Cached for 30 s: a new photo doesn't show until the cache expires.
	if _, err := s.DB.Exec(`UPDATE photos SET status = 'hidden' WHERE id = ?`, gid("pa")); err != nil {
		t.Fatal(err)
	}
	if f2, _ := s.Facets(t.Context()); f2.Total != 6 {
		t.Errorf("cache not used: %d", f2.Total)
	}
	facetCache.Lock()
	e := facetCache.m[s]
	e.at = time.Now().Add(-time.Minute)
	facetCache.m[s] = e
	facetCache.Unlock()
	if f2, _ := s.Facets(t.Context()); f2.Total != 5 {
		t.Errorf("cache not refreshed: %d", f2.Total)
	}
}

func TestGalleryPage(t *testing.T) {
	_, h := galleryServer(t, galleryFixture)
	w := get(t, h, "/")
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		`href="/p/` + gid("pa") + `/1600.jpg"`,
		`src="/p/` + gid("pa") + `/400.jpg" width="30" height="20" loading="lazy" decoding="async"`,
		`Find me`, `href="/#face"`, `id="face-file"`, `capture="user"`, "never stored", `id="tree"`, `id="tl-in"`, `id="gallery-data"`, "/static/js/removal.js", "/static/js/gallery.js", "/static/css/gallery.css",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, gid("hid")) || strings.Contains(body, "<b>Bob") || strings.Contains(body, " style=") {
		t.Error("page leaks hidden photo, unescaped author or inline style")
	}
	// The embedded JSON parses and carries facets + the first page.
	i := strings.Index(body, `id="gallery-data">`)
	j := strings.Index(body[i:], "</script>")
	raw := body[i+len(`id="gallery-data">`) : i+j]
	var boot galleryBoot
	if err := json.Unmarshal([]byte(raw), &boot); err != nil {
		t.Fatalf("boot JSON: %v\n%s", err, raw)
	}
	if boot.Facets.Total != 6 || len(boot.Page.Photos) != 6 {
		t.Errorf("boot %+v", boot.Page)
	}
	// URL filters apply to the server-rendered page; bad ones are ignored.
	w = get(t, h, "/?floor=2")
	if b := w.Body.String(); !strings.Contains(b, gid("pe")) || strings.Contains(b, `href="/p/`+gid("pa")) {
		t.Error("floor filter not applied to the page")
	}
	if w := get(t, h, "/?floor=9"); w.Code != 200 || !strings.Contains(w.Body.String(), `href="/p/`+gid("pa")) {
		t.Error("bad filter should fall back to all photos")
	}
	if w := get(t, h, "/nope"); w.Code != 404 {
		t.Errorf("/nope: %d", w.Code)
	}
}
