package app

// Part 6: "remove photos of me" requests, public side.
//
// POST /api/removal  {"photos":["id",...], "reason":"...", "contact":"..."}
//   → 201 {"ok":true,"id":N}
// Errors are JSON {"error":"..."}: 403 bad_origin, 429 rate_limited,
// 415 bad_content_type, 413 too_large, 400 bad_request / bad_photos /
// reason_too_long / contact_too_long, 500 server_error.
//
// Nothing is hidden here: the request waits as 'pending' until the admin
// approves it (Part 7). Reason and contact are never logged.
// The browser side is web/static/js/removal.js (window.OCPRemoval.open(ids)).

import (
	"encoding/json"
	"errors"
	"log"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	removalMaxBody    = 16 << 10
	removalMaxPhotos  = 50
	removalMaxReason  = 500 // runes
	removalMaxContact = 200 // runes
)

func (s *Server) routesRemoval(mux *http.ServeMux) {
	limit := NewRateLimiter(5, 10*time.Minute)
	mux.HandleFunc("POST /api/removal", func(w http.ResponseWriter, r *http.Request) {
		s.handleRemoval(w, r, limit)
	})
}

func (s *Server) handleRemoval(w http.ResponseWriter, r *http.Request, limit *RateLimiter) {
	if !SameOrigin(r) {
		removalError(w, http.StatusForbidden, "bad_origin")
		return
	}
	if !limit.Allow(ClientIP(r)) {
		w.Header().Set("Retry-After", "600")
		removalError(w, http.StatusTooManyRequests, "rate_limited")
		return
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		removalError(w, http.StatusUnsupportedMediaType, "bad_content_type")
		return
	}

	var in struct {
		Photos  []string `json:"photos"`
		Reason  string   `json:"reason"`
		Contact string   `json:"contact"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, removalMaxBody))
	if err := dec.Decode(&in); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			removalError(w, http.StatusRequestEntityTooLarge, "too_large")
			return
		}
		// Not logged: a decode error can quote parts of the body.
		removalError(w, http.StatusBadRequest, "bad_request")
		return
	}

	ids, ok := removalIDs(in.Photos)
	if !ok {
		removalError(w, http.StatusBadRequest, "bad_photos")
		return
	}
	pub, err := s.PublishedPhotos(r.Context(), ids)
	if err != nil {
		log.Printf("removal: published lookup: %v", err)
		removalError(w, http.StatusInternalServerError, "server_error")
		return
	}
	if len(pub) != len(ids) { // unknown, hidden or removed
		removalError(w, http.StatusBadRequest, "bad_photos")
		return
	}

	reason := removalText(in.Reason, true)
	contact := removalText(in.Contact, false)
	if utf8.RuneCountInString(reason) > removalMaxReason {
		removalError(w, http.StatusBadRequest, "reason_too_long")
		return
	}
	if utf8.RuneCountInString(contact) > removalMaxContact {
		removalError(w, http.StatusBadRequest, "contact_too_long")
		return
	}

	idsJSON, _ := json.Marshal(ids)
	res, err := s.DB.ExecContext(r.Context(),
		`INSERT INTO removal_requests (photo_ids, reason, contact, status, created_at) VALUES (?, ?, ?, 'pending', ?)`,
		string(idsJSON), reason, contact, time.Now().Unix())
	if err != nil {
		log.Printf("removal: insert failed: %v", err)
		removalError(w, http.StatusInternalServerError, "server_error")
		return
	}
	id, _ := res.LastInsertId()
	log.Printf("removal: request %d for %d photo(s)", id, len(ids))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": id})
}

// removalIDs checks every ID, removes duplicates (keeping order) and requires
// 1..removalMaxPhotos distinct IDs.
func removalIDs(in []string) ([]string, bool) {
	if len(in) == 0 || len(in) > 4*removalMaxPhotos {
		return nil, false
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, id := range in {
		if !ValidID(id) {
			return nil, false
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	if len(out) > removalMaxPhotos {
		return nil, false
	}
	return out, true
}

// removalText removes control characters and the invisible characters that
// can reorder or hide text on the admin page, then trims. With keepNewlines,
// \n is kept (\r\n and \r become \n, at most two in a row); otherwise line
// breaks and tabs become spaces.
func removalText(s string, keepNewlines bool) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var b strings.Builder
	b.Grow(len(s))
	nl := 0
	for _, c := range s {
		if c == '\n' && keepNewlines {
			nl++
			if nl <= 2 {
				b.WriteRune(c)
			}
			continue
		}
		if c == '\t' || c == '\n' {
			c = ' '
		}
		if unicode.IsControl(c) || removalInvisible(c) {
			continue
		}
		nl = 0
		b.WriteRune(c)
	}
	return strings.TrimSpace(b.String())
}

// removalInvisible reports bidi controls and zero-width characters. Thai text
// needs none of them.
func removalInvisible(c rune) bool {
	switch {
	case c >= 0x202A && c <= 0x202E, c >= 0x2066 && c <= 0x2069, c == 0x200E, c == 0x200F, c == 0x061C:
		return true
	case c == 0x200B, c == 0x2060, c == 0xFEFF:
		return true
	}
	return false
}

func removalError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
