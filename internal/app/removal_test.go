package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// removalSetup returns a server with published photos pub, plus one hidden
// and one removed photo, and a fresh mux (so a fresh rate limiter).
func removalSetup(t *testing.T, pub int) (s *Server, mux *http.ServeMux, ids []string, hidden, removed string) {
	t.Helper()
	s = testServer(t)
	add := func(status string) string {
		id := NewID()
		_, err := s.DB.Exec(`INSERT INTO photos (id, file, sha256, width, height, bytes, status, uploaded_at) VALUES (?, ?, ?, 10, 10, 1, ?, ?)`,
			id, "photos/"+id+".jpg", "sha-"+id, status, time.Now().Unix())
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	for i := 0; i < pub; i++ {
		ids = append(ids, add("published"))
	}
	hidden, removed = add("hidden"), add("removed")
	mux = http.NewServeMux()
	s.routesRemoval(mux)
	return
}

type removalReq struct {
	body   string
	origin string // "" = good origin, "-" = none
	ctype  string // "" = application/json
	ip     string // "" = 192.0.2.1
}

func removalDo(mux *http.ServeMux, q removalReq) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/removal", strings.NewReader(q.body))
	switch q.origin {
	case "":
		r.Header.Set("Origin", "http://example.com")
	case "-":
	default:
		r.Header.Set("Origin", q.origin)
	}
	if q.ctype == "" {
		q.ctype = "application/json"
	}
	r.Header.Set("Content-Type", q.ctype)
	if q.ip == "" {
		q.ip = "192.0.2.1"
	}
	r.RemoteAddr = q.ip + ":1234"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func removalBody(t *testing.T, photos []string, reason, contact string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"photos": photos, "reason": reason, "contact": contact})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func removalCount(t *testing.T, s *Server) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM removal_requests`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func errCode(w *httptest.ResponseRecorder) string {
	var v struct{ Error string }
	json.Unmarshal(w.Body.Bytes(), &v)
	return v.Error
}

func TestRemovalStored(t *testing.T) {
	s, mux, ids, _, _ := removalSetup(t, 2)
	body := removalBody(t, []string{ids[1], ids[0], ids[1]}, "  ไม่อยากให้มีรูปนี้\nขอบคุณ  ", " ig: @me ")
	w := removalDo(mux, removalReq{body: body, ctype: "application/json; charset=utf-8"})
	if w.Code != http.StatusCreated {
		t.Fatalf("code %d %s", w.Code, w.Body)
	}
	var out struct {
		OK bool  `json:"ok"`
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || !out.OK || out.ID == 0 {
		t.Fatalf("body %s", w.Body)
	}
	var pj, reason, contact, status string
	var created int64
	var decided *int64
	err := s.DB.QueryRow(`SELECT photo_ids, reason, contact, status, created_at, decided_at FROM removal_requests WHERE id = ?`, out.ID).
		Scan(&pj, &reason, &contact, &status, &created, &decided)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := json.Unmarshal([]byte(pj), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != ids[1] || got[1] != ids[0] {
		t.Errorf("photo_ids %q", pj)
	}
	if reason != "ไม่อยากให้มีรูปนี้\nขอบคุณ" || contact != "ig: @me" || status != "pending" || decided != nil {
		t.Errorf("row %q %q %q %v", reason, contact, status, decided)
	}
	if d := time.Now().Unix() - created; d < 0 || d > 5 {
		t.Errorf("created_at %d", created)
	}
	// Nothing is hidden until the admin approves.
	var n int
	s.DB.QueryRow(`SELECT COUNT(*) FROM photos WHERE status = 'published'`).Scan(&n)
	if n != 2 {
		t.Errorf("published %d, want 2", n)
	}
}

func TestRemovalOptionalFields(t *testing.T) {
	s, mux, ids, _, _ := removalSetup(t, 1)
	w := removalDo(mux, removalReq{body: `{"photos":["` + ids[0] + `"]}`})
	if w.Code != http.StatusCreated {
		t.Fatalf("code %d %s", w.Code, w.Body)
	}
	if removalCount(t, s) != 1 {
		t.Fatal("not stored")
	}
}

func TestRemovalBadPhotos(t *testing.T) {
	s, mux, ids, hidden, removed := removalSetup(t, 1)
	many := make([]string, 51)
	for i := range many {
		many[i] = NewID()
	}
	cases := map[string][]string{
		"hidden":          {hidden},
		"removed":         {removed},
		"unknown":         {NewID()},
		"mixed hidden":    {ids[0], hidden},
		"mixed removed":   {ids[0], removed},
		"invalid id":      {"../../etc/passwd"},
		"uppercase":       {strings.ToUpper(ids[0])},
		"empty":           {},
		"empty string":    {""},
		"51 distinct ids": many,
	}
	i := 0
	for name, photos := range cases {
		i++
		w := removalDo(mux, removalReq{body: removalBody(t, photos, "", ""), ip: fmt.Sprintf("192.0.2.%d", i)})
		if w.Code != http.StatusBadRequest || errCode(w) != "bad_photos" {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	for _, body := range []string{`{}`, `{"photos":null}`, `{"photos":"x"}`, `not json`, ``} {
		i++
		w := removalDo(mux, removalReq{body: body, ip: fmt.Sprintf("192.0.2.%d", i)})
		if w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d", body, w.Code)
		}
	}
	if n := removalCount(t, s); n != 0 {
		t.Errorf("%d rows written", n)
	}
}

func TestRemovalLimits(t *testing.T) {
	s, mux, ids, _, _ := removalSetup(t, 50)
	ip := 0
	do := func(body string) *httptest.ResponseRecorder {
		ip++
		return removalDo(mux, removalReq{body: body, ip: fmt.Sprintf("198.51.100.%d", ip)})
	}

	// 50 photos (sent twice each) is fine.
	if w := do(removalBody(t, append(ids, ids...), "", "")); w.Code != http.StatusCreated {
		t.Errorf("50 photos: %d %s", w.Code, w.Body)
	}
	// Exactly at the text limits, counted in runes (Thai is 3 bytes each).
	if w := do(removalBody(t, ids[:1], strings.Repeat("ก", 500), strings.Repeat("ข", 200))); w.Code != http.StatusCreated {
		t.Errorf("at limits: %d %s", w.Code, w.Body)
	}
	if w := do(removalBody(t, ids[:1], strings.Repeat("ก", 501), "")); w.Code != http.StatusBadRequest || errCode(w) != "reason_too_long" {
		t.Errorf("reason 501: %d %s", w.Code, w.Body)
	}
	if w := do(removalBody(t, ids[:1], "", strings.Repeat("ข", 201))); w.Code != http.StatusBadRequest || errCode(w) != "contact_too_long" {
		t.Errorf("contact 201: %d %s", w.Code, w.Body)
	}
	// Surrounding spaces don't count.
	if w := do(removalBody(t, ids[:1], "   "+strings.Repeat("a", 500)+"   ", "")); w.Code != http.StatusCreated {
		t.Errorf("trimmed reason: %d %s", w.Code, w.Body)
	}
	// Body over 16 KB.
	big := `{"photos":["` + ids[0] + `"],"reason":"` + strings.Repeat("a", 17<<10) + `"}`
	if w := do(big); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("big body: %d %s", w.Code, w.Body)
	}
	if n := removalCount(t, s); n != 3 {
		t.Errorf("%d rows, want 3", n)
	}
}

func TestRemovalOriginAndType(t *testing.T) {
	s, mux, ids, _, _ := removalSetup(t, 1)
	body := removalBody(t, ids, "", "")
	for _, o := range []string{"-", "https://evil.example", "null", "http://example.com.evil.example"} {
		if w := removalDo(mux, removalReq{body: body, origin: o}); w.Code != http.StatusForbidden {
			t.Errorf("origin %q: %d", o, w.Code)
		}
	}
	for _, ct := range []string{"text/plain", "application/x-www-form-urlencoded", "multipart/form-data; boundary=x", "application/jsonx", ";;"} {
		if w := removalDo(mux, removalReq{body: body, ctype: ct, ip: "203.0.113.9"}); w.Code != http.StatusUnsupportedMediaType {
			t.Errorf("type %q: %d", ct, w.Code)
		}
	}
	if n := removalCount(t, s); n != 0 {
		t.Errorf("%d rows written", n)
	}
	// Only POST is routed.
	r := httptest.NewRequest("GET", "/api/removal", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", w.Code)
	}
}

func TestRemovalRateLimit(t *testing.T) {
	_, mux, ids, _, _ := removalSetup(t, 1)
	body := removalBody(t, ids, "", "")
	for i := 1; i <= 5; i++ {
		if w := removalDo(mux, removalReq{body: body}); w.Code != http.StatusCreated {
			t.Fatalf("request %d: %d", i, w.Code)
		}
	}
	w := removalDo(mux, removalReq{body: body})
	if w.Code != http.StatusTooManyRequests || errCode(w) != "rate_limited" {
		t.Fatalf("6th: %d %s", w.Code, w.Body)
	}
	// Bad requests count too (spam with junk is still spam).
	if w := removalDo(mux, removalReq{body: "junk"}); w.Code != http.StatusTooManyRequests {
		t.Errorf("junk after limit: %d", w.Code)
	}
	// Another visitor is not affected.
	if w := removalDo(mux, removalReq{body: body, ip: "192.0.2.77"}); w.Code != http.StatusCreated {
		t.Errorf("other ip: %d", w.Code)
	}
	// Behind cloudflared (loopback peer) the limit follows CF-Connecting-IP.
	for i := 0; i < 6; i++ {
		r := httptest.NewRequest("POST", "/api/removal", strings.NewReader(body))
		r.Header.Set("Origin", "http://example.com")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("CF-Connecting-IP", fmt.Sprintf("2001:db8::%d", i+1))
		r.RemoteAddr = "127.0.0.1:5555"
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusCreated {
			t.Errorf("cf visitor %d: %d", i, w.Code)
		}
	}
}

func TestRemovalControlChars(t *testing.T) {
	s, mux, ids, _, _ := removalSetup(t, 1)
	reason := "\x00a\x07b\r\nc‮d​e\x1b[31m\n\n\n\nf\tg\u0085"
	contact := "x\ny\x00z⁦@\r\nme\x7f"
	w := removalDo(mux, removalReq{body: removalBody(t, ids, reason, contact)})
	if w.Code != http.StatusCreated {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var gr, gc string
	s.DB.QueryRow(`SELECT reason, contact FROM removal_requests`).Scan(&gr, &gc)
	if want := "ab\ncde[31m\n\nf g"; gr != want {
		t.Errorf("reason %q, want %q", gr, want)
	}
	if want := "x yz@ me"; gc != want {
		t.Errorf("contact %q, want %q", gc, want)
	}
	// Only invisible characters → empty, still accepted.
	if got := removalText(" \x00​\r\n ", true); got != "" {
		t.Errorf("got %q", got)
	}
	if got := removalText("a\xffb", false); got != "ab" {
		t.Errorf("invalid utf8: %q", got)
	}
}

func TestRemovalNotLogged(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	s, mux, ids, hidden, _ := removalSetup(t, 1)
	const contact = "secret-contact-7f3a@example.com"
	const reason = "secret-reason-91bc"
	send := func(photos []string, ip string) int {
		return removalDo(mux, removalReq{body: removalBody(t, photos, reason, contact), ip: ip}).Code
	}
	if c := send(ids, "192.0.2.1"); c != http.StatusCreated {
		t.Fatalf("ok path: %d", c)
	}
	if c := send([]string{hidden}, "192.0.2.2"); c != http.StatusBadRequest {
		t.Fatalf("bad path: %d", c)
	}
	removalDo(mux, removalReq{body: `{"photos":["` + ids[0] + `"],"contact":` + contact + `}`, ip: "192.0.2.3"}) // broken JSON
	s.DB.Close()                                                                                                 // force a 500
	if c := send(ids, "192.0.2.4"); c != http.StatusInternalServerError {
		t.Fatalf("db closed: %d", c)
	}
	out := buf.String()
	if !strings.Contains(out, "removal:") {
		t.Errorf("expected some log lines, got %q", out)
	}
	if strings.Contains(out, "secret-contact") || strings.Contains(out, "secret-reason") {
		t.Errorf("log contains request text: %q", out)
	}
}
