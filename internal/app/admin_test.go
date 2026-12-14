package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/achinhchin/OpenCOM-Photos/internal/events"
	"github.com/achinhchin/OpenCOM-Photos/internal/imgproc"
	"github.com/achinhchin/OpenCOM-Photos/web"
	"golang.org/x/crypto/bcrypt"
)

const testPassword = "correct horse battery"

func adminServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	s := testServer(t)
	tmpl, err := template.New("").Funcs(TemplateFuncs).ParseFS(web.Templates, "*.html", "*/*.html")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(testPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	faces, err := LoadFaceIndex(s.DB)
	if err != nil {
		t.Fatal(err)
	}
	s.Tmpl, s.Static, s.Faces = tmpl, web.Static, faces
	s.Cfg.AdminUser, s.Cfg.AdminHash = "admin", string(hash)
	loginFails = newFailCounter(5, 15*time.Minute)
	return s, s.Routes()
}

type reqOpt func(*http.Request)

func withCookie(c *http.Cookie) reqOpt { return func(r *http.Request) { r.AddCookie(c) } }
func withOrigin(o string) reqOpt       { return func(r *http.Request) { r.Header.Set("Origin", o) } }
func withHeader(k, v string) reqOpt    { return func(r *http.Request) { r.Header.Set(k, v) } }
func withIP(ip string) reqOpt          { return func(r *http.Request) { r.RemoteAddr = ip + ":1234" } }

const testOrigin = "http://example.com" // httptest.NewRequest uses Host example.com

func do(h http.Handler, method, path string, body io.Reader, opts ...reqOpt) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, body)
	if method == http.MethodPost {
		r.Header.Set("Origin", testOrigin)
	}
	for _, o := range opts {
		o(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func form(vals url.Values) (io.Reader, reqOpt) {
	return strings.NewReader(vals.Encode()), withHeader("Content-Type", "application/x-www-form-urlencoded")
}

func loginForm(user, pw string) (io.Reader, reqOpt) {
	return form(url.Values{"user": {user}, "password": {pw}})
}

func login(t *testing.T, h http.Handler) *http.Cookie {
	t.Helper()
	body, ct := loginForm("admin", testPassword)
	w := do(h, "POST", "/admin/login", body, ct)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("login: %d %s", w.Code, w.Body)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == adminCookie {
			return c
		}
	}
	t.Fatal("no session cookie")
	return nil
}

func TestAdminLogin(t *testing.T) {
	s, h := adminServer(t)
	if w := do(h, "GET", "/admin/login", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `name="password"`) {
		t.Fatalf("login page: %d", w.Code)
	}

	body, ct := loginForm("admin", testPassword)
	if w := do(h, "POST", "/admin/login", body, ct, withOrigin("https://evil.example")); w.Code != http.StatusForbidden {
		t.Fatalf("bad origin: %d", w.Code)
	}
	body, ct = loginForm("admin", testPassword)
	r := httptest.NewRequest("POST", "/admin/login", body)
	ct(r)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("no origin: %d", w.Code)
	}

	for _, c := range []struct{ user, pw string }{{"admin", "wrong password!"}, {"root", testPassword}, {"", ""}} {
		body, ct := loginForm(c.user, c.pw)
		w := do(h, "POST", "/admin/login", body, ct)
		if w.Code != http.StatusUnauthorized || len(w.Result().Cookies()) != 0 {
			t.Fatalf("%q/%q: %d %v", c.user, c.pw, w.Code, w.Result().Cookies())
		}
	}

	body, ct = loginForm("admin", testPassword)
	w = do(h, "POST", "/admin/login", body, ct)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin/" {
		t.Fatalf("login: %d %q", w.Code, w.Header().Get("Location"))
	}
	c := w.Result().Cookies()[0]
	if c.Name != adminCookie || c.Path != "/admin" || !c.HttpOnly || c.Secure || c.SameSite != http.SameSiteStrictMode || c.MaxAge != 12*3600 || len(c.Value) != 43 {
		t.Fatalf("cookie: %+v", c)
	}
	var stored string
	var exp int64
	if err := s.DB.QueryRow(`SELECT token_hash, expires_at FROM sessions`).Scan(&stored, &exp); err != nil {
		t.Fatal(err)
	}
	if stored != hashToken(c.Value) || stored == c.Value {
		t.Fatal("session must store the token's hash only")
	}
	if d := time.Until(time.Unix(exp, 0)); d < 11*time.Hour || d > 13*time.Hour {
		t.Fatalf("expires in %v", d)
	}
	if w := do(h, "GET", "/admin/", nil, withCookie(c)); w.Code != 200 {
		t.Fatalf("dashboard: %d", w.Code)
	}

	// Behind cloudflared the cookie is Secure.
	body, ct = loginForm("admin", testPassword)
	w = do(h, "POST", "/admin/login", body, ct, withHeader("CF-Visitor", `{"scheme":"https"}`))
	if !w.Result().Cookies()[0].Secure {
		t.Fatal("cookie not Secure over https")
	}

	// Logout deletes the session.
	if w := do(h, "POST", "/admin/logout", nil, withCookie(c)); w.Code != http.StatusSeeOther {
		t.Fatalf("logout: %d", w.Code)
	}
	if w := do(h, "GET", "/admin/", nil, withCookie(c)); w.Code != http.StatusSeeOther {
		t.Fatalf("after logout: %d", w.Code)
	}
}

func TestAdminLoginRateLimit(t *testing.T) {
	_, h := adminServer(t)
	for i := 0; i < 5; i++ {
		body, ct := loginForm("admin", "nope nope nope")
		if w := do(h, "POST", "/admin/login", body, ct, withIP("192.0.2.7")); w.Code != http.StatusUnauthorized {
			t.Fatalf("try %d: %d", i, w.Code)
		}
	}
	body, ct := loginForm("admin", testPassword)
	if w := do(h, "POST", "/admin/login", body, ct, withIP("192.0.2.7")); w.Code != http.StatusTooManyRequests {
		t.Fatalf("6th try: %d", w.Code)
	}
	body, ct = loginForm("admin", testPassword)
	if w := do(h, "POST", "/admin/login", body, ct, withIP("192.0.2.8")); w.Code != http.StatusSeeOther {
		t.Fatalf("other IP: %d", w.Code)
	}
	// Successful logins do not count.
	for i := 0; i < 7; i++ {
		body, ct := loginForm("admin", testPassword)
		if w := do(h, "POST", "/admin/login", body, ct, withIP("192.0.2.9")); w.Code != http.StatusSeeOther {
			t.Fatalf("good login %d: %d", i, w.Code)
		}
	}
}

func TestAdminLoginRateLimitParallel(t *testing.T) {
	_, h := adminServer(t)
	codes := make(chan int, 20)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body, ct := loginForm("admin", "wrong wrong wrong")
			codes <- do(h, "POST", "/admin/login", body, ct, withIP("192.0.2.50")).Code
		}()
	}
	wg.Wait()
	close(codes)
	n := map[int]int{}
	for c := range codes {
		n[c]++
	}
	if n[http.StatusUnauthorized] != 5 || n[http.StatusTooManyRequests] != 15 {
		t.Fatalf("parallel tries: %v", n)
	}
}

func TestAdminNotConfigured(t *testing.T) {
	s, h := adminServer(t)
	s.Cfg.AdminHash = ""
	if w := do(h, "GET", "/admin/login", nil); !strings.Contains(w.Body.String(), "admin not configured") {
		t.Fatal("login page should say admin not configured")
	}
	body, ct := loginForm("admin", "")
	if w := do(h, "POST", "/admin/login", body, ct); w.Code != http.StatusServiceUnavailable || len(w.Result().Cookies()) != 0 {
		t.Fatalf("login without hash: %d", w.Code)
	}
}

// routePath turns a route pattern into a method and a concrete path.
func routePath(pattern string) (string, string) {
	method, path, _ := strings.Cut(pattern, " ")
	path = strings.NewReplacer("{$}", "", "{id}", "abcdefghijklmnop", "{file}", "400.jpg").Replace(path)
	return method, path
}

func TestAdminRoutesNeedSession(t *testing.T) {
	s, h := adminServer(t)
	expired := &http.Cookie{Name: adminCookie, Value: strings.Repeat("A", 43)}
	if _, err := s.DB.Exec(`INSERT INTO sessions (token_hash, expires_at) VALUES (?, ?)`, hashToken(expired.Value), time.Now().Add(-time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	routes := append(s.adminRoutes(), adminRoute{"GET /admin/no-such-page", nil}, adminRoute{"POST /admin/api/no-such", nil}, adminRoute{"GET /admin", nil})
	for _, rt := range routes {
		method, path := routePath(rt.pattern)
		for name, opts := range map[string][]reqOpt{"none": nil, "expired": {withCookie(expired)}, "garbage": {withCookie(&http.Cookie{Name: adminCookie, Value: "x"})}} {
			w := do(h, method, path, strings.NewReader("{}"), opts...)
			loc := w.Header().Get("Location")
			switch {
			case path == "/admin":
				if w.Code/100 != 3 || loc != "/admin/" {
					t.Errorf("%s %s (%s): %d", method, path, name, w.Code)
				}
			case method == "GET" && !strings.HasPrefix(path, "/admin/api/"):
				if w.Code != http.StatusSeeOther || loc != "/admin/login" {
					t.Errorf("%s %s (%s): %d %q", method, path, name, w.Code, loc)
				}
			default:
				if w.Code != http.StatusUnauthorized {
					t.Errorf("%s %s (%s): %d", method, path, name, w.Code)
				}
			}
		}
	}

	// With a session, every POST still needs this site's Origin.
	c := login(t, h)
	for _, rt := range s.adminRoutes() {
		method, path := routePath(rt.pattern)
		if method != "POST" {
			continue
		}
		if w := do(h, method, path, strings.NewReader("{}"), withCookie(c), withOrigin("https://evil.example")); w.Code != http.StatusForbidden {
			t.Errorf("%s with bad origin: %d", path, w.Code)
		}
	}
}

func TestAdminSessionCleanup(t *testing.T) {
	s, _ := adminServer(t)
	now := time.Now().Unix()
	s.DB.Exec(`INSERT INTO sessions VALUES ('old', ?), ('new', ?)`, now-10, now+1000)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.sessionCleanup(ctx); close(done) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		var n int
		s.DB.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n)
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("sessions left: %d", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
}

// ---- fixtures ----

var testSeq int

// addPhoto inserts a photo row (and its thumbnail files) directly.
func addPhoto(t *testing.T, s *Server, exifTime sql.NullInt64, camera string, status string) string {
	t.Helper()
	testSeq++
	id := NewID()
	_, err := s.DB.Exec(`INSERT INTO photos (id, file, sha256, taken_at, exif_time, width, height, bytes, camera, status, faces_done, uploaded_at)
		VALUES (?, ?, ?, ?, ?, 400, 300, 10, ?, ?, 1, ?)`, id, "photos/"+id+".jpg", fmt.Sprint("sha", testSeq, id), exifTime, exifTime, camera, status, testSeq)
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(s.Cfg.DataDir+"/thumbs", 0o700)
	os.MkdirAll(s.Cfg.DataDir+"/photos", 0o700)
	for _, p := range []string{s.OriginalPath(id), s.ThumbPath(id, imgproc.Small), s.ThumbPath(id, imgproc.Large)} {
		os.WriteFile(p, []byte("jpeg"), 0o600)
	}
	return id
}

func addFace(t *testing.T, s *Server, photo string) {
	t.Helper()
	emb := make([]float32, EmbDim)
	emb[0] = 1
	if _, err := s.DB.Exec(`INSERT INTO faces (photo_id, x, y, w, h, score, emb) VALUES (?, 0, 0, 0.1, 0.1, 0.9, ?)`, photo, EncodeEmb(emb)); err != nil {
		t.Fatal(err)
	}
}

func at(hhmm string) sql.NullInt64 {
	t, _ := time.ParseInLocation("15:04", hhmm, events.Bangkok)
	return sql.NullInt64{Int64: events.Day.Add(time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute).Unix(), Valid: true}
}

func bulkPost(t *testing.T, h http.Handler, c *http.Cookie, v any) (int, int64) {
	t.Helper()
	b, _ := json.Marshal(v)
	w := do(h, "POST", "/admin/api/photos/bulk", bytes.NewReader(b), withCookie(c), withHeader("Content-Type", "application/json"))
	var out struct{ Changed int64 }
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out.Changed
}

func col[T any](t *testing.T, s *Server, q string, args ...any) T {
	t.Helper()
	var v T
	if err := s.DB.QueryRow(q, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return v
}

func TestAdminBulk(t *testing.T) {
	s, h := adminServer(t)
	c := login(t, h)
	a := addPhoto(t, s, at("10:30"), "Cam A", "published")
	b := addPhoto(t, s, at("13:30"), "Cam A", "published")
	r := addPhoto(t, s, at("14:00"), "Cam B", "removed")
	addFace(t, s, a)
	addFace(t, s, b)
	s.reloadFaces()

	type m = map[string]any
	check := func(req m, wantCode int, wantN int64) {
		t.Helper()
		code, n := bulkPost(t, h, c, req)
		if code != wantCode || (code == 200 && n != wantN) {
			t.Fatalf("%v: %d changed %d", req, code, n)
		}
	}
	// Event with a fixed floor sets the floor.
	check(m{"ids": []string{a, b}, "action": "event", "value": "workshop1"}, 200, 2)
	if col[int](t, s, `SELECT floor FROM photos WHERE id = ?`, a) != 5 || col[string](t, s, `SELECT event FROM photos WHERE id = ?`, b) != "workshop1" {
		t.Fatal("event/floor not set")
	}
	// "other" keeps the floor unless one is chosen.
	check(m{"ids": []string{a}, "action": "event", "value": "other"}, 200, 1)
	if col[int](t, s, `SELECT floor FROM photos WHERE id = ?`, a) != 5 {
		t.Fatal("other changed the floor")
	}
	check(m{"ids": []string{a}, "action": "event", "value": "other", "floor": 2}, 200, 1)
	if col[int](t, s, `SELECT floor FROM photos WHERE id = ?`, a) != 2 {
		t.Fatal("other + floor not set")
	}
	check(m{"ids": []string{a}, "action": "floor", "value": 4}, 200, 1)
	if col[int](t, s, `SELECT floor FROM photos WHERE id = ?`, a) != 4 {
		t.Fatal("floor not set")
	}
	check(m{"ids": []string{a}, "action": "floor", "value": 3}, 400, 0)
	check(m{"ids": []string{a}, "action": "event", "value": "nope"}, 400, 0)

	// Author: new name, existing id, clear.
	check(m{"ids": []string{a, b}, "action": "author", "value": "  Jane   Doe "}, 200, 2)
	jane := col[int64](t, s, `SELECT id FROM authors WHERE name = 'Jane Doe'`)
	check(m{"ids": []string{b}, "action": "author", "value": nil}, 200, 1)
	if col[sql.NullInt64](t, s, `SELECT author_id FROM photos WHERE id = ?`, b).Valid {
		t.Fatal("author not cleared")
	}
	check(m{"ids": []string{b}, "action": "author", "value": jane}, 200, 1)
	check(m{"ids": []string{b}, "action": "author", "value": 9999}, 400, 0)
	check(m{"ids": []string{b}, "action": "author", "value": ""}, 400, 0)

	// Hide / publish only toggle published <-> hidden; removed stays removed.
	check(m{"ids": []string{a, r}, "action": "hide"}, 200, 1)
	if col[string](t, s, `SELECT status FROM photos WHERE id = ?`, a) != "hidden" || s.Faces.Len() != 1 {
		t.Fatalf("hide: status or face index (%d)", s.Faces.Len())
	}
	check(m{"ids": []string{a, r}, "action": "publish"}, 200, 1)
	if col[string](t, s, `SELECT status FROM photos WHERE id = ?`, r) != "removed" || s.Faces.Len() != 2 {
		t.Fatal("publish touched a removed photo or index not reloaded")
	}

	// Requeue drops old faces; indexing-off photos (2) stay off.
	s.DB.Exec(`UPDATE photos SET faces_done = 2 WHERE id = ?`, r)
	check(m{"ids": []string{a, r}, "action": "requeue"}, 200, 1)
	if col[int](t, s, `SELECT faces_done FROM photos WHERE id = ?`, a) != 0 || col[int](t, s, `SELECT COUNT(*) FROM faces WHERE photo_id = ?`, a) != 0 ||
		col[int](t, s, `SELECT faces_done FROM photos WHERE id = ?`, r) != 2 || s.Faces.Len() != 1 {
		t.Fatal("requeue")
	}

	// Delete removes rows and files.
	check(m{"ids": []string{b, b}, "action": "delete"}, 200, 1)
	if col[int](t, s, `SELECT COUNT(*) FROM photos WHERE id = ?`, b) != 0 || s.Faces.Len() != 0 {
		t.Fatal("delete")
	}
	for _, p := range []string{s.OriginalPath(b), s.ThumbPath(b, imgproc.Small), s.ThumbPath(b, imgproc.Large)} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s still there", p)
		}
	}

	// Validation.
	check(m{"ids": []string{"../../etc/passwd"}, "action": "hide"}, 400, 0)
	check(m{"ids": []string{}, "action": "hide"}, 400, 0)
	check(m{"ids": []string{a}, "action": "explode"}, 400, 0)
	check(m{"ids": []string{a}, "action": "hide", "extra": 1}, 400, 0)
	many := make([]string, 1001)
	for i := range many {
		many[i] = a
	}
	check(m{"ids": many, "action": "hide"}, 400, 0)
}

func TestAdminPhotosAPI(t *testing.T) {
	s, h := adminServer(t)
	c := login(t, h)
	var ids []string
	for _, tm := range []string{"10:30", "09:15", "13:30"} {
		ids = append(ids, addPhoto(t, s, at(tm), "Cam", "published"))
	}
	ids = append(ids, addPhoto(t, s, sql.NullInt64{}, "", "hidden"), addPhoto(t, s, sql.NullInt64{}, "", "removed"))
	s.DB.Exec(`UPDATE photos SET event = 'qa', floor = 4 WHERE id = ?`, ids[2])

	type page struct {
		Photos []adminPhoto
		Next   string
	}
	get := func(q string) page {
		t.Helper()
		w := do(h, "GET", "/admin/api/photos?"+q, nil, withCookie(c))
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", q, w.Code, w.Body)
		}
		var p page
		json.Unmarshal(w.Body.Bytes(), &p)
		return p
	}
	var got []adminPhoto
	cursor := ""
	for i := 0; ; i++ {
		p := get("limit=2&cursor=" + url.QueryEscape(cursor))
		got = append(got, p.Photos...)
		if p.Next == "" {
			break
		}
		cursor = p.Next
		if i > 5 {
			t.Fatal("paging does not end")
		}
	}
	if len(got) != 5 || got[0].ID != ids[1] || got[1].ID != ids[0] || got[2].ID != ids[2] || got[3].TakenAt != 0 || got[4].TakenAt != 0 {
		t.Fatalf("order: %+v", got)
	}
	if got[0].Status != "published" || got[1].Camera != "Cam" {
		t.Fatalf("fields: %+v", got[0])
	}
	// 10:30 on floor 0 suggests events running at that time.
	if len(got[1].Suggest) == 0 || got[1].Suggest[0].ID != "workshop1" || got[2].Suggest != nil {
		t.Fatalf("suggest: %v %v", got[1].Suggest, got[2].Suggest)
	}
	if p := get("status=hidden"); len(p.Photos) != 1 || p.Photos[0].ID != ids[3] {
		t.Fatalf("status filter: %+v", p)
	}
	if p := get("untagged=1&status=published"); len(p.Photos) != 2 {
		t.Fatalf("untagged: %d", len(p.Photos))
	}
	if p := get("event=qa"); len(p.Photos) != 1 {
		t.Fatalf("event: %d", len(p.Photos))
	}
	if p := get("from=10:00&to=14:00"); len(p.Photos) != 2 {
		t.Fatalf("time range: %d", len(p.Photos))
	}
	if p := get("author=none&camera=Cam&floor=0"); len(p.Photos) != 2 {
		t.Fatalf("author/camera/floor: %d", len(p.Photos))
	}
	for _, q := range []string{"status=gone", "event=x", "floor=3", "author=x", "cursor=bad", "limit=0", "from=25:00"} {
		if w := do(h, "GET", "/admin/api/photos?"+q, nil, withCookie(c)); w.Code != 400 {
			t.Errorf("%s: %d", q, w.Code)
		}
	}

	// Admin thumbnails: any status, private.
	w := do(h, "GET", "/admin/p/"+ids[4]+"/400.jpg", nil, withCookie(c))
	if w.Code != 200 || w.Header().Get("Cache-Control") != "private, no-store" || w.Body.String() != "jpeg" {
		t.Fatalf("thumb: %d %q", w.Code, w.Header().Get("Cache-Control"))
	}
	for _, p := range []string{"/admin/p/" + ids[4] + "/original", "/admin/p/abc/400.jpg", "/admin/p/" + NewID() + "/1600.jpg"} {
		if w := do(h, "GET", p, nil, withCookie(c)); w.Code != 404 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

func TestParseShift(t *testing.T) {
	for in, want := range map[string]int64{
		"+00:15:00": 900, "-00:15:00": -900, "1:30": 5400, "-90s": -90, "90": 90, "-90": -90,
		"1h30m": 5400, "+2d": 172800, " - 1h ": -3600, "+00:00:00": 0, "25:00:00": 90000,
	} {
		if got, err := parseShift(in); err != nil || got != want {
			t.Errorf("%q: %d %v", in, got, err)
		}
	}
	for _, in := range []string{"", "+", "abc", "1:60", "00:00:99", "1x", "99999999999", "1h 2q"} {
		if _, err := parseShift(in); err == nil {
			t.Errorf("%q should fail", in)
		}
	}
	if formatShift(-5400) != "-01:30:00" || formatShift(61) != "+00:01:01" {
		t.Error("formatShift")
	}
}

func TestAdminClockShift(t *testing.T) {
	s, h := adminServer(t)
	c := login(t, h)
	t0 := at("10:00")
	a := addPhoto(t, s, t0, "Nikon Z6", "published")
	noTime := addPhoto(t, s, sql.NullInt64{}, "Nikon Z6", "published")
	other := addPhoto(t, s, t0, "Sony A7", "published")
	unknown := addPhoto(t, s, t0, "", "published")

	shift := func(camera, v string) string {
		body, ct := form(url.Values{"camera": {camera}, "shift": {v}})
		w := do(h, "POST", "/admin/clocks/shift", body, ct, withCookie(c))
		return w.Header().Get("Location")
	}
	if loc := shift("Nikon Z6", "+00:15:00"); loc != "/admin/clocks?m=saved" {
		t.Fatalf("shift: %q", loc)
	}
	if got := col[int64](t, s, `SELECT taken_at FROM photos WHERE id = ?`, a); got != t0.Int64+900 {
		t.Fatalf("taken_at %d", got-t0.Int64)
	}
	// A second shift replaces the first (computed from exif_time, not added).
	shift("Nikon Z6", "-90s")
	if got := col[int64](t, s, `SELECT taken_at FROM photos WHERE id = ?`, a); got != t0.Int64-90 {
		t.Fatalf("taken_at %d", got-t0.Int64)
	}
	if col[int64](t, s, `SELECT exif_time FROM photos WHERE id = ?`, a) != t0.Int64 ||
		col[int64](t, s, `SELECT seconds FROM time_shifts WHERE camera = 'Nikon Z6'`) != -90 ||
		col[sql.NullInt64](t, s, `SELECT taken_at FROM photos WHERE id = ?`, noTime).Valid ||
		col[int64](t, s, `SELECT taken_at FROM photos WHERE id = ?`, other) != t0.Int64 {
		t.Fatal("shift touched the wrong rows")
	}
	if loc := shift("", "+1h"); loc != "/admin/clocks?m=not-found" || col[int64](t, s, `SELECT taken_at FROM photos WHERE id = ?`, unknown) != t0.Int64 {
		t.Fatalf("empty camera: %q", loc)
	}
	if loc := shift("Canon", "+1h"); loc != "/admin/clocks?m=not-found" {
		t.Fatalf("unknown camera: %q", loc)
	}
	if loc := shift("Nikon Z6", "soon"); loc != "/admin/clocks?m=shift" {
		t.Fatalf("bad shift: %q", loc)
	}
	w := do(h, "GET", "/admin/clocks", nil, withCookie(c))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "-00:01:30") || !strings.Contains(w.Body.String(), "2026-12-12 09:58:30") {
		t.Fatalf("clocks page: %d", w.Code)
	}
}

func TestAdminRemovals(t *testing.T) {
	s, h := adminServer(t)
	c := login(t, h)
	p1 := addPhoto(t, s, at("10:00"), "", "published")
	p2 := addPhoto(t, s, at("10:05"), "", "published")
	p3 := addPhoto(t, s, at("10:10"), "", "published")
	addFace(t, s, p1)
	s.reloadFaces()
	ids, _ := json.Marshal([]string{p1, p2})
	s.DB.Exec(`INSERT INTO removal_requests (id, photo_ids, reason, contact, created_at) VALUES (1, ?, 'my face', 'me@example.com', 1), (2, ?, 'x', 'line:abc', 2)`, string(ids), string(ids))

	w := do(h, "GET", "/admin/removals", nil, withCookie(c))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "me@example.com") || !strings.Contains(w.Body.String(), "/admin/p/"+p1+"/400.jpg") {
		t.Fatalf("removals page: %d", w.Code)
	}

	decide := func(id, action string, photos ...string) string {
		v := url.Values{"id": {id}, "action": {action}, "photo": photos}
		body, ct := form(v)
		return do(h, "POST", "/admin/removals/decide", body, ct, withCookie(c)).Header().Get("Location")
	}
	if loc := decide("1", "approve", p3); loc != "/admin/removals?m=none-ticked" {
		t.Fatalf("photo not in request: %q", loc)
	}
	if loc := decide("1", "approve", p1, p3); loc != "/admin/removals?m=approved" {
		t.Fatalf("approve: %q", loc)
	}
	if col[string](t, s, `SELECT status FROM photos WHERE id = ?`, p1) != "removed" ||
		col[string](t, s, `SELECT status FROM photos WHERE id = ?`, p2) != "published" ||
		col[string](t, s, `SELECT status FROM photos WHERE id = ?`, p3) != "published" || s.Faces.Len() != 0 {
		t.Fatal("approve statuses")
	}
	if col[string](t, s, `SELECT status FROM removal_requests WHERE id = 1`) != "approved" ||
		col[string](t, s, `SELECT contact FROM removal_requests WHERE id = 1`) != "" ||
		!col[sql.NullInt64](t, s, `SELECT decided_at FROM removal_requests WHERE id = 1`).Valid {
		t.Fatal("request 1 not closed")
	}
	if loc := decide("1", "reject"); loc != "/admin/removals?m=not-found" {
		t.Fatalf("decide twice: %q", loc)
	}
	if loc := decide("2", "reject", p2); loc != "/admin/removals?m=rejected" {
		t.Fatalf("reject: %q", loc)
	}
	if col[string](t, s, `SELECT status FROM removal_requests WHERE id = 2`) != "rejected" ||
		col[string](t, s, `SELECT contact FROM removal_requests WHERE id = 2`) != "" ||
		col[string](t, s, `SELECT status FROM photos WHERE id = ?`, p2) != "published" {
		t.Fatal("reject")
	}
	if loc := decide("2", "maybe"); loc != "/admin/removals?m=bad-input" {
		t.Fatalf("bad action: %q", loc)
	}
	if w := do(h, "GET", "/admin/removals", nil, withCookie(c)); strings.Contains(w.Body.String(), "line:abc") {
		t.Fatal("closed request shows contact")
	}
}

func TestAdminDeleteAllFaces(t *testing.T) {
	s, h := adminServer(t)
	c := login(t, h)
	a := addPhoto(t, s, at("10:00"), "", "published")
	b := addPhoto(t, s, at("10:00"), "", "published")
	addFace(t, s, a)
	s.DB.Exec(`UPDATE photos SET faces_done = 0 WHERE id = ?`, b)
	s.reloadFaces()

	post := func(path string, v url.Values) string {
		body, ct := form(v)
		return do(h, "POST", path, body, ct, withCookie(c)).Header().Get("Location")
	}
	if loc := post("/admin/faces/delete-all", url.Values{"confirm": {"delete"}}); loc != "/admin/?m=confirm" || col[int](t, s, `SELECT COUNT(*) FROM faces`) != 1 {
		t.Fatalf("without typed confirm: %q", loc)
	}
	if loc := post("/admin/faces/delete-all", url.Values{"confirm": {"DELETE"}}); loc != "/admin/?m=faces-deleted" {
		t.Fatalf("delete: %q", loc)
	}
	if col[int](t, s, `SELECT COUNT(*) FROM faces`) != 0 || col[int](t, s, `SELECT COUNT(*) FROM photos WHERE faces_done != 2`) != 0 || s.Faces.Len() != 0 {
		t.Fatal("face data not deleted")
	}
	if w := do(h, "GET", "/admin/?m=faces-deleted", nil, withCookie(c)); w.Code != 200 || !strings.Contains(w.Body.String(), "/admin/faces/reindex") {
		t.Fatal("dashboard should offer re-enable")
	}
	post("/admin/faces/reindex", nil)
	if col[int](t, s, `SELECT COUNT(*) FROM photos WHERE faces_done = 0`) != 2 {
		t.Fatal("reindex")
	}
}

func TestAdminAuthors(t *testing.T) {
	s, h := adminServer(t)
	c := login(t, h)
	a := addPhoto(t, s, at("10:00"), "", "published")
	b := addPhoto(t, s, at("10:00"), "", "published")
	s.DB.Exec(`UPDATE photos SET exif_artist = 'JD' WHERE id IN (?, ?)`, a, b)
	post := func(path string, v url.Values) string {
		body, ct := form(v)
		return do(h, "POST", path, body, ct, withCookie(c)).Header().Get("Location")
	}
	if loc := post("/admin/authors/new", url.Values{"name": {"Ann"}}); loc != "/admin/authors?m=saved" {
		t.Fatal(loc)
	}
	if loc := post("/admin/authors/new", url.Values{"name": {"Ann"}}); loc != "/admin/authors?m=name-taken" {
		t.Fatal(loc)
	}
	if loc := post("/admin/authors/new", url.Values{"name": {strings.Repeat("x", 81)}}); loc != "/admin/authors?m=name" {
		t.Fatal(loc)
	}
	ann := col[int64](t, s, `SELECT id FROM authors WHERE name = 'Ann'`)
	s.DB.Exec(`UPDATE photos SET author_id = ? WHERE id = ?`, ann, a)
	// Without overwrite only b (no author) gets the new author.
	if loc := post("/admin/authors/assign", url.Values{"artist": {"JD"}, "author": {"new"}, "new_name": {"John D"}}); loc != "/admin/authors?m=assigned" {
		t.Fatal(loc)
	}
	john := col[int64](t, s, `SELECT id FROM authors WHERE name = 'John D'`)
	if col[int64](t, s, `SELECT author_id FROM photos WHERE id = ?`, a) != ann || col[int64](t, s, `SELECT author_id FROM photos WHERE id = ?`, b) != john {
		t.Fatal("assign without overwrite")
	}
	post("/admin/authors/assign", url.Values{"artist": {"JD"}, "author": {fmt.Sprint(john)}, "overwrite": {"1"}})
	if col[int64](t, s, `SELECT author_id FROM photos WHERE id = ?`, a) != john {
		t.Fatal("assign with overwrite")
	}
	if loc := post("/admin/authors/rename", url.Values{"id": {fmt.Sprint(john)}, "name": {"John Doe"}}); loc != "/admin/authors?m=saved" || col[string](t, s, `SELECT name FROM authors WHERE id = ?`, john) != "John Doe" {
		t.Fatal("rename", loc)
	}
	if loc := post("/admin/authors/rename", url.Values{"id": {fmt.Sprint(john)}, "name": {"Ann"}}); loc != "/admin/authors?m=name-taken" {
		t.Fatal(loc)
	}
	if loc := post("/admin/authors/delete", url.Values{"id": {fmt.Sprint(john)}}); loc != "/admin/authors?m=deleted" {
		t.Fatal(loc)
	}
	if col[int](t, s, `SELECT COUNT(*) FROM photos WHERE author_id IS NULL`) != 2 || col[int](t, s, `SELECT COUNT(*) FROM photos`) != 2 {
		t.Fatal("delete author should keep photos with NULL author")
	}
	if w := do(h, "GET", "/admin/authors", nil, withCookie(c)); w.Code != 200 || !strings.Contains(w.Body.String(), "JD") {
		t.Fatalf("authors page %d", w.Code)
	}
}

func TestAdminUpload(t *testing.T) {
	s, h := adminServer(t)
	c := login(t, h)
	up := func(body []byte, opts ...reqOpt) (int, map[string]any) {
		w := do(h, "POST", "/admin/api/upload?name=a.jpg", bytes.NewReader(body), append([]reqOpt{withCookie(c), withHeader("Content-Type", "image/jpeg")}, opts...)...)
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	img := testJPEG(t, 320, 240, 9, exifTIFF(1, "Fuji", "X-T5", "Kim", "2026:12:12 11:00:00", ""))
	code, out := up(img)
	if code != 200 || out["dup"] != false || !ValidID(fmt.Sprint(out["id"])) {
		t.Fatalf("upload: %d %v", code, out)
	}
	if col[string](t, s, `SELECT orig_name FROM photos WHERE id = ?`, out["id"]) != "a.jpg" {
		t.Fatal("name not kept")
	}
	if code, out2 := up(img); code != 200 || out2["dup"] != true || out2["id"] != out["id"] {
		t.Fatalf("dup: %d %v", code, out2)
	}

	// Multipart with a single file.
	var mb bytes.Buffer
	mw := multipart.NewWriter(&mb)
	mw.WriteField("note", "ignored")
	fw, _ := mw.CreateFormFile("file", "b.jpg")
	fw.Write(testJPEG(t, 200, 200, 10, nil))
	mw.Close()
	w := do(h, "POST", "/admin/api/upload", &mb, withCookie(c), withHeader("Content-Type", mw.FormDataContentType()))
	if w.Code != 200 || col[int](t, s, `SELECT COUNT(*) FROM photos WHERE orig_name = 'b.jpg'`) != 1 {
		t.Fatalf("multipart: %d %s", w.Code, w.Body)
	}

	if code, out := up([]byte("GIF89a not a jpeg")); code != http.StatusUnsupportedMediaType || out["error"] != "not_jpeg" {
		t.Fatalf("not jpeg: %d %v", code, out)
	}
	bad := append([]byte{0xFF, 0xD8, 0xFF, 0xDB}, bytes.Repeat([]byte{1}, 50)...)
	if code, out := up(bad); code != http.StatusUnprocessableEntity && code != http.StatusUnsupportedMediaType {
		t.Fatalf("broken jpeg: %d %v", code, out)
	}
	old := MaxUploadBytes
	MaxUploadBytes = 1000
	defer func() { MaxUploadBytes = old }()
	if code, out := up(testJPEG(t, 300, 300, 11, nil)); code != http.StatusRequestEntityTooLarge || out["error"] != "too_big" {
		t.Fatalf("too big: %d %v", code, out)
	}
	if code, out := up(bytes.Repeat([]byte{0xFF}, 2<<20)); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over the body limit: %d %v", code, out)
	}
}

func TestAdminPagesRender(t *testing.T) {
	s, h := adminServer(t)
	c := login(t, h)
	addPhoto(t, s, at("10:00"), "Cam <b>", "published")
	for _, p := range []string{"/admin/", "/admin/upload", "/admin/photos", "/admin/authors", "/admin/clocks", "/admin/removals", "/admin/?m=saved"} {
		w := do(h, "GET", p, nil, withCookie(c))
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, `href="/admin/"`) || !strings.Contains(body, "admin.css") || strings.Contains(body, "Cam <b>") {
			t.Errorf("%s: %d", p, w.Code)
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: cache-control %q", p, w.Header().Get("Cache-Control"))
		}
	}
	if w := do(h, "GET", "/admin/api/health", nil, withCookie(c)); w.Code != 200 || !strings.Contains(w.Body.String(), `"worker":"down"`) {
		t.Fatalf("health: %d %s", w.Code, w.Body)
	}
}
