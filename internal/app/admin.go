package app

// Part 7: Admin area. This file: routes, login, sessions, middleware, admin
// file URLs, dashboard and face-data actions. Other admin files:
//   admin_photos.go  upload, photo list API, bulk actions
//   admin_manage.go  authors, camera clocks, removal requests

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/achinhchin/OpenCOM-Photos/internal/imgproc"
	"golang.org/x/crypto/bcrypt"
)

const (
	adminCookie     = "ocp_admin"
	sessionLifetime = 12 * time.Hour
	formMaxBytes    = 64 << 10
)

// adminRoute is one route behind the admin session check.
type adminRoute struct {
	pattern string
	h       http.HandlerFunc
}

// adminRoutes is the single table of session-protected routes (the tests
// check every entry is blocked without a session).
func (s *Server) adminRoutes() []adminRoute {
	return []adminRoute{
		{"GET /admin/{$}", s.adminDashboard},
		{"POST /admin/logout", s.adminLogout},
		{"GET /admin/p/{id}/{file}", s.adminFile},
		{"GET /admin/api/health", s.adminHealth},
		{"POST /admin/faces/delete-all", s.adminFacesDeleteAll},
		{"POST /admin/faces/reindex", s.adminFacesReindex},

		{"GET /admin/upload", s.adminUploadPage},
		{"POST /admin/api/upload", s.adminUpload},
		{"GET /admin/photos", s.adminPhotosPage},
		{"GET /admin/api/photos", s.adminPhotosAPI},
		{"POST /admin/api/photos/bulk", s.adminBulk},

		{"GET /admin/authors", s.adminAuthorsPage},
		{"POST /admin/authors/new", s.adminAuthorNew},
		{"POST /admin/authors/rename", s.adminAuthorRename},
		{"POST /admin/authors/delete", s.adminAuthorDelete},
		{"POST /admin/authors/assign", s.adminAuthorAssign},

		{"GET /admin/clocks", s.adminClocksPage},
		{"POST /admin/clocks/shift", s.adminClockShift},

		{"GET /admin/password", s.adminPasswordPage},
		{"POST /admin/password", s.adminPasswordChange},

		{"GET /admin/removals", s.adminRemovalsPage},
		{"POST /admin/removals/decide", s.adminRemovalDecide},
	}
}

func (s *Server) routesAdmin(mux *http.ServeMux) {
	mux.HandleFunc("GET /admin/login", s.adminLoginPage)
	mux.HandleFunc("POST /admin/login", s.adminLogin)
	sub := http.NewServeMux()
	for _, r := range s.adminRoutes() {
		sub.HandleFunc(r.pattern, r.h)
	}
	// Everything else under /admin/ (including unknown paths) needs a session.
	mux.Handle("/admin/", s.requireAdmin(sub))
}

func init() {
	startHooks = append(startHooks, (*Server).sessionCleanup)
}

// ---- login rate limit (failures only) ----

type failCounter struct {
	mu   sync.Mutex
	max  int
	per  time.Duration
	hits map[string]*window
}

func newFailCounter(max int, per time.Duration) *failCounter {
	return &failCounter{max: max, per: per, hits: map[string]*window{}}
}

// Try counts an attempt for key and reports whether it is within the limit.
// Check and count happen under one lock before the slow bcrypt, so parallel
// requests cannot all slip past the check; a success calls Reset, so only
// failures stay counted.
func (f *failCounter) Try(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	if len(f.hits) > 10000 { // keep memory bounded
		for k, v := range f.hits {
			if now.Sub(v.start) > f.per {
				delete(f.hits, k)
			}
		}
	}
	w := f.hits[key]
	if w == nil || now.Sub(w.start) > f.per {
		f.hits[key] = &window{start: now, n: 1}
		return true
	}
	if w.n >= f.max {
		return false
	}
	w.n++
	return true
}

func (f *failCounter) Reset(key string) {
	f.mu.Lock()
	delete(f.hits, key)
	f.mu.Unlock()
}

var loginFails = newFailCounter(5, 15*time.Minute)

// ---- sessions ----

func hashToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" ||
		strings.Contains(r.Header.Get("CF-Visitor"), "https")
}

func (s *Server) newSession(w http.ResponseWriter, r *http.Request) error {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	tok := base64.RawURLEncoding.EncodeToString(b)
	exp := time.Now().Add(sessionLifetime)
	if _, err := s.DB.ExecContext(r.Context(), `INSERT INTO sessions (token_hash, expires_at) VALUES (?, ?)`, hashToken(tok), exp.Unix()); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: adminCookie, Value: tok, Path: "/admin",
		MaxAge: int(sessionLifetime / time.Second), HttpOnly: true,
		Secure: isHTTPS(r), SameSite: http.SameSiteStrictMode,
	})
	return nil
}

// validSession reports whether the request carries an unexpired session.
func (s *Server) validSession(r *http.Request) bool {
	c, err := r.Cookie(adminCookie)
	if err != nil || len(c.Value) != 43 {
		return false
	}
	var one int
	err = s.DB.QueryRowContext(r.Context(), `SELECT 1 FROM sessions WHERE token_hash = ? AND expires_at > ?`,
		hashToken(c.Value), time.Now().Unix()).Scan(&one)
	return err == nil
}

func (s *Server) sessionCleanup(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if _, err := s.DB.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, time.Now().Unix()); err != nil {
			log.Printf("session cleanup: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// requireAdmin lets a request through only with a valid session; every
// state-changing request must also come from this site.
func (s *Server) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !s.validSession(r) {
			if (r.Method == http.MethodGet || r.Method == http.MethodHead) && !strings.HasPrefix(r.URL.Path, "/admin/api/") {
				http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
				return
			}
			jsonError(w, http.StatusUnauthorized, "login", "กรุณาเข้าสู่ระบบใหม่ (please log in again)")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !SameOrigin(r) {
			jsonError(w, http.StatusForbidden, "origin", "Forbidden")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---- login / logout ----

type loginView struct {
	Error         string
	NotConfigured bool
	Changed       bool // just changed the password (Part 10)
}

func (s *Server) renderLogin(w http.ResponseWriter, code int, v loginView) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	s.Render(w, "admin_login.html", Page{Title: "Admin login", Nav: "admin", CSS: []string{"admin.css"}, JS: []string{"admin.js"}, Data: v})
}

func (s *Server) adminLoginPage(w http.ResponseWriter, r *http.Request) {
	if s.validSession(r) {
		http.Redirect(w, r, "/admin/", http.StatusSeeOther)
		return
	}
	s.renderLogin(w, http.StatusOK, loginView{NotConfigured: s.adminHash() == "", Changed: r.URL.Query().Get("changed") == "1"})
}

func (s *Server) adminLogin(w http.ResponseWriter, r *http.Request) {
	if !SameOrigin(r) {
		Fail(w, http.StatusForbidden, nil)
		return
	}
	hash := s.adminHash()
	if hash == "" {
		s.renderLogin(w, http.StatusServiceUnavailable, loginView{NotConfigured: true})
		return
	}
	ip := ClientIP(r)
	if !loginFails.Try(ip) {
		s.renderLogin(w, http.StatusTooManyRequests, loginView{Error: "ลองผิดหลายครั้งเกินไป รอ 15 นาที (too many tries, wait 15 minutes)"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, formMaxBytes)
	user, pw := r.PostFormValue("user"), r.PostFormValue("password")
	// Compare fixed-size digests so neither length nor content leaks; bcrypt always runs.
	uh, wh := sha256.Sum256([]byte(user)), sha256.Sum256([]byte(s.Cfg.AdminUser))
	userOK := subtle.ConstantTimeCompare(uh[:], wh[:]) == 1
	pwOK := bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
	if !userOK || !pwOK {
		s.renderLogin(w, http.StatusUnauthorized, loginView{Error: "ชื่อผู้ใช้หรือรหัสผ่านไม่ถูกต้อง (wrong user or password)"})
		return
	}
	loginFails.Reset(ip)
	if err := s.newSession(w, r); err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	http.Redirect(w, r, "/admin/", http.StatusSeeOther)
}

func (s *Server) adminLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(adminCookie); err == nil {
		if _, err := s.DB.Exec(`DELETE FROM sessions WHERE token_hash = ?`, hashToken(c.Value)); err != nil {
			Fail(w, http.StatusInternalServerError, err)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: "", Path: "/admin", MaxAge: -1, HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}

// ---- shared helpers ----

// adminView wraps every admin page's data with the section and a flash message.
type adminView struct {
	Section string
	Flash   string
	Bad     bool
	V       any
}

// Flash messages are fixed strings chosen by code, never reflected input.
var flashes = map[string]string{
	"faces-deleted": "ลบข้อมูลใบหน้าทั้งหมดแล้ว การจัดทำดัชนีใบหน้าปิดอยู่ (all face data deleted; indexing is off)",
	"faces-reindex": "เปิดการจัดทำดัชนีใบหน้าอีกครั้งแล้ว (face indexing re-enabled)",
	"confirm":       "พิมพ์ DELETE ให้ถูกต้องเพื่อยืนยัน (type DELETE to confirm)",
	"saved":         "บันทึกแล้ว (saved)",
	"deleted":       "ลบแล้ว (deleted)",
	"name":          "ชื่อไม่ถูกต้อง: 1–80 ตัวอักษร (invalid name)",
	"name-taken":    "มีชื่อนี้อยู่แล้ว (name already exists)",
	"not-found":     "ไม่พบรายการ (not found)",
	"bad-input":     "ข้อมูลไม่ถูกต้อง (invalid input)",
	"shift":         "รูปแบบเวลาไม่ถูกต้อง เช่น +00:15:00 หรือ -90s (invalid shift)",
	"none-ticked":   "ยังไม่ได้เลือกรูป (no photo ticked)",
	"approved":      "อนุมัติแล้ว รูปถูกนำออก (approved, photos removed)",
	"rejected":      "ปฏิเสธคำขอแล้ว (request rejected)",
	"assigned":      "กำหนดช่างภาพแล้ว (author assigned)",
}

var badFlashes = map[string]bool{"confirm": true, "name": true, "name-taken": true, "not-found": true, "bad-input": true, "shift": true, "none-ticked": true}

func (s *Server) adminPage(w http.ResponseWriter, r *http.Request, tmpl, title, section string, v any, js ...string) {
	av := adminView{Section: section, V: v}
	if c := r.URL.Query().Get("m"); flashes[c] != "" {
		av.Flash, av.Bad = flashes[c], badFlashes[c]
	}
	s.Render(w, tmpl, Page{Title: title, Nav: "admin", Admin: true, CSS: []string{"admin.css"}, JS: append([]string{"admin.js"}, js...), Data: av})
}

// back redirects to path with a flash code (post/redirect/get for forms).
func back(w http.ResponseWriter, r *http.Request, path, code string) {
	http.Redirect(w, r, path+"?m="+code, http.StatusSeeOther)
}

func adminWriteJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("write json: %v", err)
	}
}

func jsonError(w http.ResponseWriter, code int, errCode, msg string) {
	adminWriteJSON(w, code, map[string]string{"error": errCode, "message": msg})
}

func placeholders(n int) string {
	return "?" + strings.Repeat(",?", n-1)
}

func (s *Server) reloadFaces() {
	if s.Faces == nil {
		return
	}
	if err := s.Faces.Reload(s.DB); err != nil {
		log.Printf("face index reload: %v", err)
	}
}

// formID parses a positive integer form value; 0 if missing or invalid.
func formID(r *http.Request, k string) int64 {
	n, err := strconv.ParseInt(r.PostFormValue(k), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// ---- admin file URLs ----

func (s *Server) adminFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	size := 0
	switch r.PathValue("file") {
	case "400.jpg":
		size = imgproc.Small
	case "1600.jpg":
		size = imgproc.Large
	}
	if size == 0 || !ValidID(id) {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(s.ThumbPath(id, size))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, "", st.ModTime(), f)
}

// ---- dashboard ----

type dashView struct {
	Published, Hidden, Removed int
	Faces                      int
	Indexed, Queue, Failed     int
	Disabled                   int
	Pending                    int
	Untagged, NoAuthor         int
}

func (s *Server) adminDashboard(w http.ResponseWriter, r *http.Request) {
	var v dashView
	err := s.DB.QueryRowContext(r.Context(), `SELECT
		(SELECT COUNT(*) FROM photos WHERE status = 'published'),
		(SELECT COUNT(*) FROM photos WHERE status = 'hidden'),
		(SELECT COUNT(*) FROM photos WHERE status = 'removed'),
		(SELECT COUNT(*) FROM faces),
		(SELECT COUNT(*) FROM photos WHERE faces_done = 1),
		(SELECT COUNT(*) FROM photos WHERE faces_done = 0),
		(SELECT COUNT(*) FROM photos WHERE faces_done = -1),
		(SELECT COUNT(*) FROM photos WHERE faces_done = 2),
		(SELECT COUNT(*) FROM removal_requests WHERE status = 'pending'),
		(SELECT COUNT(*) FROM photos WHERE event = '' AND status != 'removed'),
		(SELECT COUNT(*) FROM photos WHERE author_id IS NULL AND status != 'removed')`).
		Scan(&v.Published, &v.Hidden, &v.Removed, &v.Faces, &v.Indexed, &v.Queue, &v.Failed, &v.Disabled, &v.Pending, &v.Untagged, &v.NoAuthor)
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	s.adminPage(w, r, "admin_dashboard.html", "Admin", "dash", v)
}

// adminHealth asks the face worker without waiting long: it serves one
// request at a time, so /health can sit behind a slow embed.
func (s *Server) adminHealth(w http.ResponseWriter, r *http.Request) {
	state := "down"
	if s.Face != nil {
		done := make(chan bool, 1)
		go func() { done <- s.Face.Healthy() }()
		select {
		case ok := <-done:
			if ok {
				state = "ok"
			}
		case <-time.After(2 * time.Second):
			state = "busy"
		}
	}
	queue := 0
	if err := s.DB.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM photos WHERE faces_done = 0`).Scan(&queue); err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	adminWriteJSON(w, http.StatusOK, map[string]any{"worker": state, "queue": queue})
}

// adminFacesDeleteAll deletes every embedding and turns indexing off
// (faces_done = 2; the queue only picks 0).
func (s *Server) adminFacesDeleteAll(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, formMaxBytes)
	if r.PostFormValue("confirm") != "DELETE" {
		back(w, r, "/admin/", "confirm")
		return
	}
	if err := s.deleteAllFaces(r.Context()); err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	back(w, r, "/admin/", "faces-deleted")
}

// deleteAllFaces runs in one transaction; setting the queued 0s to 2 as well
// makes an embed that is in flight discard its result.
func (s *Server) deleteAllFaces(ctx context.Context) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM faces`); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE photos SET faces_done = 2`); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if s.Faces != nil {
		return s.Faces.Reload(s.DB)
	}
	return nil
}

func (s *Server) adminFacesReindex(w http.ResponseWriter, r *http.Request) {
	if _, err := s.DB.ExecContext(r.Context(), `UPDATE photos SET faces_done = 0 WHERE faces_done = 2`); err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	KickFaces()
	back(w, r, "/admin/", "faces-reindex")
}
