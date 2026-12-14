package app

// Part 10: change the admin password from the browser. The bcrypt hash is kept
// in settings('admin_hash') and overrides OCP_ADMIN_HASH from .env once set.

import (
	"database/sql"
	"errors"
	"log"
	"net/http"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

const minPasswordLen = 8

// adminHash returns the stored hash if the password was changed in the admin,
// else the one from the environment.
func (s *Server) adminHash() string {
	var h string
	err := s.DB.QueryRow(`SELECT value FROM settings WHERE key = 'admin_hash'`).Scan(&h)
	if err == nil && h != "" {
		return h
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		log.Printf("settings: %v", err)
	}
	return s.Cfg.AdminHash
}

func init() {
	flashes["pw-wrong"] = "รหัสผ่านปัจจุบันไม่ถูกต้อง (current password is wrong)"
	flashes["pw-short"] = "รหัสผ่านใหม่ต้องยาวอย่างน้อย 8 ตัวอักษร (new password: at least 8 characters)"
	flashes["pw-mismatch"] = "รหัสผ่านใหม่ทั้งสองช่องไม่ตรงกัน (the two new passwords differ)"
	flashes["pw-limit"] = "ลองผิดหลายครั้งเกินไป รอ 15 นาที (too many tries, wait 15 minutes)"
	for _, k := range []string{"pw-wrong", "pw-short", "pw-mismatch", "pw-limit"} {
		badFlashes[k] = true
	}
}

func (s *Server) adminPasswordPage(w http.ResponseWriter, r *http.Request) {
	s.adminPage(w, r, "admin_password.html", "เปลี่ยนรหัสผ่าน", "password", struct{ Min int }{minPasswordLen})
}

func (s *Server) adminPasswordChange(w http.ResponseWriter, r *http.Request) {
	ip := ClientIP(r)
	if !loginFails.Try(ip) { // wrong current passwords count like failed logins
		back(w, r, "/admin/password", "pw-limit")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, formMaxBytes)
	cur, pw, pw2 := r.PostFormValue("current"), r.PostFormValue("new"), r.PostFormValue("confirm")
	if bcrypt.CompareHashAndPassword([]byte(s.adminHash()), []byte(cur)) != nil {
		back(w, r, "/admin/password", "pw-wrong")
		return
	}
	loginFails.Reset(ip)
	if utf8.RuneCountInString(pw) < minPasswordLen || len(pw) > 72 { // bcrypt uses at most 72 bytes
		back(w, r, "/admin/password", "pw-short")
		return
	}
	if pw != pw2 {
		back(w, r, "/admin/password", "pw-mismatch")
		return
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), 12)
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	tx, err := s.DB.Begin()
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO settings(key, value) VALUES ('admin_hash', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, string(h)); err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	if _, err := tx.Exec(`DELETE FROM sessions`); err != nil { // log out every device
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	if err := tx.Commit(); err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	log.Printf("admin: password changed, all sessions ended")
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: "", Path: "/admin", MaxAge: -1, HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/admin/login?changed=1", http.StatusSeeOther)
}
