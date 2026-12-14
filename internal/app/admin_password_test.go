package app

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func pwForm(cur, pw, pw2 string) (*strings.Reader, reqOpt) {
	r, ct := form(url.Values{"current": {cur}, "new": {pw}, "confirm": {pw2}})
	return r.(*strings.Reader), ct
}

func TestAdminPasswordChange(t *testing.T) {
	s, h := adminServer(t)
	c := login(t, h)
	other := login(t, h) // a second device

	// The page renders behind the session.
	if w := do(h, "GET", "/admin/password", nil, withCookie(c)); w.Code != 200 || !strings.Contains(w.Body.String(), `name="current"`) {
		t.Fatalf("page: %d", w.Code)
	}
	if w := do(h, "GET", "/admin/password", nil); w.Code != http.StatusSeeOther {
		t.Fatalf("page without session: %d", w.Code)
	}

	cases := []struct{ cur, pw, pw2, code string }{
		{"wrong", "newpassword1", "newpassword1", "pw-wrong"},
		{testPassword, "short", "short", "pw-short"},
		{testPassword, strings.Repeat("x", 73), strings.Repeat("x", 73), "pw-short"},
		{testPassword, "newpassword1", "newpassword2", "pw-mismatch"},
	}
	for _, tc := range cases {
		body, ct := pwForm(tc.cur, tc.pw, tc.pw2)
		w := do(h, "POST", "/admin/password", body, ct, withCookie(c))
		if w.Code != http.StatusSeeOther || !strings.HasSuffix(w.Header().Get("Location"), "m="+tc.code) {
			t.Fatalf("%+v: %d %s", tc, w.Code, w.Header().Get("Location"))
		}
	}
	if s.adminHash() != s.Cfg.AdminHash {
		t.Fatal("hash changed by a rejected attempt")
	}

	// Bad origin is refused by the admin middleware.
	body, ct := pwForm(testPassword, "newpassword1", "newpassword1")
	if w := do(h, "POST", "/admin/password", body, ct, withCookie(c), withOrigin("https://evil.example")); w.Code != http.StatusForbidden {
		t.Fatalf("bad origin: %d", w.Code)
	}

	// Success: stored, every session ended, old password no longer works, new one does.
	body, ct = pwForm(testPassword, "newpassword1", "newpassword1")
	w := do(h, "POST", "/admin/password", body, ct, withCookie(c))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin/login?changed=1" {
		t.Fatalf("change: %d %s", w.Code, w.Header().Get("Location"))
	}
	var n int
	s.DB.QueryRow(`SELECT count(*) FROM sessions`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d sessions left", n)
	}
	for _, ck := range []*http.Cookie{c, other} {
		if w := do(h, "GET", "/admin/", nil, withCookie(ck)); w.Code != http.StatusSeeOther {
			t.Fatalf("old session still works: %d", w.Code)
		}
	}
	if s.adminHash() == s.Cfg.AdminHash {
		t.Fatal("hash not stored")
	}
	lb, lct := loginForm("admin", testPassword)
	if w := do(h, "POST", "/admin/login", lb, lct); w.Code != http.StatusUnauthorized {
		t.Fatalf("old password: %d", w.Code)
	}
	lb, lct = loginForm("admin", "newpassword1")
	if w := do(h, "POST", "/admin/login", lb, lct); w.Code != http.StatusSeeOther {
		t.Fatalf("new password: %d", w.Code)
	}
	if w := do(h, "GET", "/admin/login?changed=1", nil); !strings.Contains(w.Body.String(), "password changed") {
		t.Fatal("no changed notice")
	}
}

func TestAdminPasswordRateLimit(t *testing.T) {
	_, h := adminServer(t)
	c := login(t, h)
	var last string
	for i := 0; i < 7; i++ {
		body, ct := pwForm("wrong", "newpassword1", "newpassword1")
		last = do(h, "POST", "/admin/password", body, ct, withCookie(c)).Header().Get("Location")
	}
	if !strings.HasSuffix(last, "m=pw-limit") {
		t.Fatalf("no limit after 7 wrong tries: %s", last)
	}
}
