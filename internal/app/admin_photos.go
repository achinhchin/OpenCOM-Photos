package app

// Part 7: upload, the admin photo list API and bulk actions.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/achinhchin/OpenCOM-Photos/internal/events"
	"github.com/achinhchin/OpenCOM-Photos/internal/exif"
	"github.com/achinhchin/OpenCOM-Photos/internal/imgproc"
)

// ---- upload ----

func (s *Server) adminUploadPage(w http.ResponseWriter, r *http.Request) {
	s.adminPage(w, r, "admin_upload.html", "Upload", "upload", map[string]int64{"MaxMB": MaxUploadBytes >> 20}, "admin-upload.js")
}

type uploadResult struct {
	ID  string `json:"id"`
	Dup bool   `json:"dup"`
}

// adminUpload stores one photo per request: either the raw body (name in
// ?name=) or a multipart form with a single file.
func (s *Server) adminUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxUploadBytes+1<<20)
	var body io.Reader = r.Body
	name := r.URL.Query().Get("name")
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "multipart/form-data" {
		mr, err := r.MultipartReader()
		if err != nil {
			jsonError(w, http.StatusBadRequest, "bad_request", "คำขอไม่ถูกต้อง (bad request)")
			return
		}
		for {
			p, err := mr.NextPart()
			if err != nil {
				s.uploadError(w, err)
				return
			}
			if p.FileName() != "" {
				body, name = p, p.FileName()
				break
			}
			p.Close()
		}
	}
	id, dup, err := s.Ingest(r.Context(), body, name)
	if err != nil {
		s.uploadError(w, err)
		return
	}
	adminWriteJSON(w, http.StatusOK, uploadResult{ID: id, Dup: dup})
}

func (s *Server) uploadError(w http.ResponseWriter, err error) {
	var mbe *http.MaxBytesError
	switch {
	case errors.Is(err, ErrTooBig) || errors.As(err, &mbe):
		jsonError(w, http.StatusRequestEntityTooLarge, "too_big", fmt.Sprintf("ไฟล์ใหญ่เกิน %d MB (file too big)", MaxUploadBytes>>20))
	case errors.Is(err, imgproc.ErrNotJPEG):
		jsonError(w, http.StatusUnsupportedMediaType, "not_jpeg", "ไม่ใช่ไฟล์ JPEG (not a JPEG)")
	case errors.Is(err, imgproc.ErrTooLarge):
		jsonError(w, http.StatusUnprocessableEntity, "too_large", "ภาพใหญ่เกิน 60 ล้านพิกเซล (over 60 MP)")
	case errors.Is(err, imgproc.ErrBadImage):
		jsonError(w, http.StatusUnprocessableEntity, "bad_image", "อ่านไฟล์ภาพไม่ได้ (cannot read image)")
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		jsonError(w, http.StatusBadRequest, "bad_request", "ไม่พบไฟล์ (no file)")
	default:
		Fail(w, http.StatusInternalServerError, err)
	}
}

// ---- photo list ----

type eventRef struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Floor int    `json:"floor"`
}

type authorRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type photosMeta struct {
	Events  []eventRef  `json:"events"`
	Floors  []int       `json:"floors"`
	Authors []authorRef `json:"authors"`
	Cameras []string    `json:"cameras"`
}

func (s *Server) adminPhotosPage(w http.ResponseWriter, r *http.Request) {
	m := photosMeta{Floors: events.Floors, Authors: []authorRef{}, Cameras: []string{}}
	for _, e := range events.All {
		m.Events = append(m.Events, eventRef{e.ID, e.Name, e.Floor})
	}
	var err error
	if m.Authors, err = s.authorRefs(r.Context()); err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT DISTINCT camera FROM photos WHERE camera != '' ORDER BY camera`)
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			Fail(w, http.StatusInternalServerError, err)
			return
		}
		m.Cameras = append(m.Cameras, c)
	}
	s.adminPage(w, r, "admin_photos.html", "Photos", "photos", m, "admin-photos.js")
}

func (s *Server) authorRefs(ctx context.Context) ([]authorRef, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name FROM authors ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []authorRef{}
	for rows.Next() {
		var a authorRef
		if err := rows.Scan(&a.ID, &a.Name); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// adminPhoto is PhotoJSON plus what only the admin sees.
type adminPhoto struct {
	PhotoJSON
	Camera    string     `json:"camera,omitempty"`
	Name      string     `json:"name,omitempty"` // original file name
	Artist    string     `json:"artist,omitempty"`
	AuthorID  int64      `json:"authorId,omitempty"`
	Faces     int        `json:"faces"`
	FacesDone int        `json:"facesDone"` // 0 queued, 1 done, -1 failed, 2 indexing off
	Suggest   []eventRef `json:"suggest,omitempty"`
}

// extraScan feeds ScanPhoto's columns plus extra destinations after them.
type extraScan struct {
	r     scanner
	extra []any
}

func (e extraScan) Scan(dest ...any) error { return e.r.Scan(append(dest, e.extra...)...) }

const (
	photosPageDefault = 120
	photosPageMax     = 300
)

// adminParseClock reads "HH:MM" on the event day, or unix seconds.
func adminParseClock(v string) (int64, bool) {
	if strings.Contains(v, ":") {
		t, err := time.ParseInLocation("15:04", v, events.Bangkok)
		if err != nil {
			return 0, false
		}
		return events.Day.Add(time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute).Unix(), true
	}
	n, err := strconv.ParseInt(v, 10, 64)
	return n, err == nil
}

// adminPhotosAPI lists photos of any status.
//
//	status   published|hidden|removed
//	event    event ID, or "none" for untagged
//	floor    0 (unknown), 1, 2, 4, 5
//	author   author ID, or "none"
//	camera   exact camera key
//	untagged 1 = event not set
//	from,to  "HH:MM" on the event day or unix seconds (from inclusive, to exclusive)
//	cursor   from the previous page's "next": "<taken_at>.<id>" or "n.<id>" (no time)
//	limit    1..300, default 120
//
// Sort: taken_at ascending with unknown times last, then id.
func (s *Server) adminPhotosAPI(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	where := []string{"1=1"}
	var args []any
	bad := func() {
		jsonError(w, http.StatusBadRequest, "bad_filter", "ตัวกรองไม่ถูกต้อง (invalid filter)")
	}

	if v := q.Get("status"); v != "" {
		if v != "published" && v != "hidden" && v != "removed" {
			bad()
			return
		}
		where, args = append(where, "p.status = ?"), append(args, v)
	}
	if v := q.Get("event"); v != "" {
		if v == "none" {
			v = ""
		} else if _, ok := events.ByID(v); !ok {
			bad()
			return
		}
		where, args = append(where, "p.event = ?"), append(args, v)
	}
	if q.Get("untagged") == "1" {
		where = append(where, "p.event = ''")
	}
	if v := q.Get("floor"); v != "" {
		f, err := strconv.Atoi(v)
		if err != nil || (f != 0 && !events.ValidFloor(f)) {
			bad()
			return
		}
		where, args = append(where, "p.floor = ?"), append(args, f)
	}
	if v := q.Get("author"); v != "" {
		if v == "none" {
			where = append(where, "p.author_id IS NULL")
		} else {
			id, err := strconv.ParseInt(v, 10, 64)
			if err != nil || id <= 0 {
				bad()
				return
			}
			where, args = append(where, "p.author_id = ?"), append(args, id)
		}
	}
	if v := q.Get("camera"); v != "" {
		if len(v) > 500 {
			bad()
			return
		}
		where, args = append(where, "p.camera = ?"), append(args, v)
	}
	if v := q.Get("from"); v != "" {
		t, ok := adminParseClock(v)
		if !ok {
			bad()
			return
		}
		where, args = append(where, "p.taken_at >= ?"), append(args, t)
	}
	if v := q.Get("to"); v != "" {
		t, ok := adminParseClock(v)
		if !ok {
			bad()
			return
		}
		where, args = append(where, "p.taken_at < ?"), append(args, t)
	}
	if v := q.Get("cursor"); v != "" {
		ts, id, ok := strings.Cut(v, ".")
		if !ok || !ValidID(id) {
			bad()
			return
		}
		if ts == "n" {
			where, args = append(where, "(p.taken_at IS NULL AND p.id > ?)"), append(args, id)
		} else {
			t, err := strconv.ParseInt(ts, 10, 64)
			if err != nil {
				bad()
				return
			}
			where = append(where, "(p.taken_at > ? OR (p.taken_at = ? AND p.id > ?) OR p.taken_at IS NULL)")
			args = append(args, t, t, id)
		}
	}
	limit := photosPageDefault
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > photosPageMax {
			bad()
			return
		}
		limit = n
	}

	query := `SELECT ` + PhotoCols + `, p.camera, p.orig_name, p.exif_artist, p.author_id, p.faces_done,
		(SELECT COUNT(*) FROM faces f WHERE f.photo_id = p.id)
		FROM ` + PhotoFrom + ` WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY p.taken_at IS NULL, p.taken_at, p.id LIMIT ?`
	rows, err := s.DB.QueryContext(r.Context(), query, append(args, limit+1)...)
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	defer rows.Close()
	out := []adminPhoto{}
	for rows.Next() {
		var p adminPhoto
		var author sql.NullInt64
		p.PhotoJSON, err = ScanPhoto(extraScan{rows, []any{&p.Camera, &p.Name, &p.Artist, &author, &p.FacesDone, &p.Faces}})
		if err != nil {
			Fail(w, http.StatusInternalServerError, err)
			return
		}
		p.AuthorID = author.Int64
		if p.Event == "" && p.TakenAt != 0 {
			p.Suggest = suggest(p.TakenAt, p.Floor)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[limit-1]
		if last.TakenAt == 0 { // TakenAt 0 means NULL (ScanPhoto)
			next = "n." + last.ID
		} else {
			next = strconv.FormatInt(last.TakenAt, 10) + "." + last.ID
		}
	}
	adminWriteJSON(w, http.StatusOK, map[string]any{"photos": out, "next": next})
}

// suggest lists the events running at t on floor (0 = any), shortest slot
// first: a stage or workshop is a better guess than an all-day event.
func suggest(t int64, floor int) []eventRef {
	evs := events.Suggest(time.Unix(t, 0).In(events.Bangkok), floor)
	span := func(e events.Event) time.Duration {
		s, _ := e.StartTime()
		en, _ := e.EndTime()
		return en.Sub(s)
	}
	sort.SliceStable(evs, func(i, j int) bool { return span(evs[i]) < span(evs[j]) })
	var out []eventRef
	for _, e := range evs {
		out = append(out, eventRef{e.ID, e.Name, e.Floor})
	}
	return out
}

// ---- bulk actions ----

const bulkMax = 1000

type bulkReq struct {
	IDs    []string        `json:"ids"`
	Action string          `json:"action"`
	Value  json.RawMessage `json:"value"`
	Floor  *int            `json:"floor"` // with action "event": floor for events without a fixed floor
}

var errBulk = errors.New("invalid bulk request")

func (s *Server) adminBulk(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	var req bulkReq
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "bad_request", "คำขอไม่ถูกต้อง (bad request)")
		return
	}
	n, err := s.bulk(r.Context(), req)
	if errors.Is(err, errBulk) {
		jsonError(w, http.StatusBadRequest, "bad_request", "คำขอไม่ถูกต้อง (bad request)")
		return
	}
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	adminWriteJSON(w, http.StatusOK, map[string]int64{"changed": n})
}

// bulk applies one action to up to 1000 photos and returns rows changed.
func (s *Server) bulk(ctx context.Context, req bulkReq) (int64, error) {
	if len(req.IDs) == 0 || len(req.IDs) > bulkMax {
		return 0, errBulk
	}
	seen := map[string]bool{}
	ids := make([]any, 0, len(req.IDs))
	for _, id := range req.IDs {
		if !ValidID(id) {
			return 0, errBulk
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	in := ` id IN (` + placeholders(len(ids)) + `)`
	exec := func(q string, pre ...any) (int64, error) {
		res, err := s.DB.ExecContext(ctx, q+in, append(pre, ids...)...)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	}

	switch req.Action {
	case "event":
		var ev string
		if err := json.Unmarshal(req.Value, &ev); err != nil {
			return 0, errBulk
		}
		floor := -1 // keep
		if ev != "" {
			e, ok := events.ByID(ev)
			if !ok {
				return 0, errBulk
			}
			if e.Floor > 0 {
				floor = e.Floor
			}
		}
		// "other" (and untagging) keep the floor unless one is chosen.
		if floor < 0 && req.Floor != nil {
			if *req.Floor != 0 && !events.ValidFloor(*req.Floor) {
				return 0, errBulk
			}
			floor = *req.Floor
		}
		if floor < 0 {
			return exec(`UPDATE photos SET event = ? WHERE`, ev)
		}
		return exec(`UPDATE photos SET event = ?, floor = ? WHERE`, ev, floor)
	case "floor":
		var f int
		if err := json.Unmarshal(req.Value, &f); err != nil || (f != 0 && !events.ValidFloor(f)) {
			return 0, errBulk
		}
		return exec(`UPDATE photos SET floor = ? WHERE`, f)
	case "author":
		author, err := s.resolveAuthor(ctx, req.Value)
		if err != nil {
			return 0, err
		}
		return exec(`UPDATE photos SET author_id = ? WHERE`, author)
	case "hide", "publish":
		// Only toggles published <-> hidden: an approved removal stays removed.
		from, to := "published", "hidden"
		if req.Action == "publish" {
			from, to = "hidden", "published"
		}
		n, err := exec(`UPDATE photos SET status = ? WHERE status = ? AND`, to, from)
		if err == nil && n > 0 {
			s.reloadFaces()
		}
		return n, err
	case "delete":
		return s.deletePhotos(ctx, ids)
	case "requeue":
		// Old faces go in the same transaction, or re-indexing would add duplicates.
		// Photos with indexing turned off (2) stay off.
		tx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`DELETE FROM faces WHERE photo_id IN (SELECT id FROM photos WHERE faces_done != 2 AND`+in+`)`, ids...); err != nil {
			return 0, err
		}
		res, err := tx.Exec(`UPDATE photos SET faces_done = 0 WHERE faces_done != 2 AND`+in, ids...)
		if err != nil {
			return 0, err
		}
		if err := tx.Commit(); err != nil {
			return 0, err
		}
		s.reloadFaces()
		KickFaces()
		return res.RowsAffected()
	}
	return 0, errBulk
}

// resolveAuthor turns a bulk "author" value into an author_id: null clears,
// a number must exist, a string is a name (created if new).
func (s *Server) resolveAuthor(ctx context.Context, raw json.RawMessage) (any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var id int64
	if err := json.Unmarshal(raw, &id); err == nil {
		var one int
		if err := s.DB.QueryRowContext(ctx, `SELECT 1 FROM authors WHERE id = ?`, id).Scan(&one); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, errBulk
			}
			return nil, err
		}
		return id, nil
	}
	var name string
	if err := json.Unmarshal(raw, &name); err != nil {
		return nil, errBulk
	}
	name, ok := cleanName(name)
	if !ok {
		return nil, errBulk
	}
	return s.authorByName(ctx, name)
}

// cleanName validates an author name: 1–80 characters, no control characters.
func cleanName(s string) (string, bool) {
	if !utf8.ValidString(s) {
		return "", false
	}
	s = strings.Join(strings.Fields(exif.Clean(s)), " ")
	n := utf8.RuneCountInString(s)
	return s, n >= 1 && n <= 80
}

// authorByName returns the author's id, creating the author if needed.
func (s *Server) authorByName(ctx context.Context, name string) (int64, error) {
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO authors (name) VALUES (?) ON CONFLICT(name) DO NOTHING`, name); err != nil {
		return 0, err
	}
	var id int64
	err := s.DB.QueryRowContext(ctx, `SELECT id FROM authors WHERE name = ?`, name).Scan(&id)
	return id, err
}

// deletePhotos removes rows (faces cascade) in one transaction, then the
// files, then reloads the face index once.
func (s *Server) deletePhotos(ctx context.Context, ids []any) (int64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id FROM photos WHERE id IN (`+placeholders(len(ids))+`)`, ids...)
	if err != nil {
		return 0, err
	}
	var found []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		found = append(found, id)
	}
	rows.Close()
	if len(found) == 0 {
		return 0, nil
	}
	if _, err := tx.Exec(`DELETE FROM photos WHERE id IN (`+placeholders(len(ids))+`)`, ids...); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	var firstErr error
	for _, id := range found {
		for _, p := range []string{s.OriginalPath(id), s.ThumbPath(id, imgproc.Large), s.ThumbPath(id, imgproc.Small)} {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
				firstErr = err
			}
		}
	}
	s.reloadFaces()
	return int64(len(found)), firstErr
}
