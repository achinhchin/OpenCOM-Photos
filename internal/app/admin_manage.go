package app

// Part 7: authors, camera clocks and removal requests (server-rendered forms).

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/achinhchin/OpenCOM-Photos/internal/events"
)

// ---- authors ----

type authorRow struct {
	ID    int64
	Name  string
	Count int
}

type artistRow struct {
	Artist     string
	Count      int
	Unassigned int
}

type authorsView struct {
	Authors []authorRow
	Artists []artistRow
}

func (s *Server) adminAuthorsPage(w http.ResponseWriter, r *http.Request) {
	var v authorsView
	ctx := r.Context()
	rows, err := s.DB.QueryContext(ctx, `SELECT a.id, a.name, COUNT(p.id) FROM authors a LEFT JOIN photos p ON p.author_id = a.id GROUP BY a.id ORDER BY a.name`)
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	for rows.Next() {
		var a authorRow
		if err := rows.Scan(&a.ID, &a.Name, &a.Count); err != nil {
			rows.Close()
			Fail(w, http.StatusInternalServerError, err)
			return
		}
		v.Authors = append(v.Authors, a)
	}
	rows.Close()
	rows, err = s.DB.QueryContext(ctx, `SELECT exif_artist, COUNT(*), SUM(author_id IS NULL) FROM photos WHERE exif_artist != '' GROUP BY exif_artist ORDER BY COUNT(*) DESC, exif_artist`)
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var a artistRow
		if err := rows.Scan(&a.Artist, &a.Count, &a.Unassigned); err != nil {
			Fail(w, http.StatusInternalServerError, err)
			return
		}
		v.Artists = append(v.Artists, a)
	}
	s.adminPage(w, r, "admin_authors.html", "Authors", "authors", v)
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE")
}

func (s *Server) adminAuthorNew(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, formMaxBytes)
	name, ok := cleanName(r.PostFormValue("name"))
	if !ok {
		back(w, r, "/admin/authors", "name")
		return
	}
	_, err := s.DB.ExecContext(r.Context(), `INSERT INTO authors (name) VALUES (?)`, name)
	if isUnique(err) {
		back(w, r, "/admin/authors", "name-taken")
		return
	}
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	back(w, r, "/admin/authors", "saved")
}

func (s *Server) adminAuthorRename(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, formMaxBytes)
	id := formID(r, "id")
	name, ok := cleanName(r.PostFormValue("name"))
	if !ok {
		back(w, r, "/admin/authors", "name")
		return
	}
	res, err := s.DB.ExecContext(r.Context(), `UPDATE authors SET name = ? WHERE id = ?`, name, id)
	if isUnique(err) {
		back(w, r, "/admin/authors", "name-taken")
		return
	}
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		back(w, r, "/admin/authors", "not-found")
		return
	}
	back(w, r, "/admin/authors", "saved")
}

// adminAuthorDelete deletes an author; their photos keep NULL author.
func (s *Server) adminAuthorDelete(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, formMaxBytes)
	id := formID(r, "id")
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	defer tx.Rollback()
	// Explicit, so it does not depend on the foreign_keys pragma.
	if _, err := tx.Exec(`UPDATE photos SET author_id = NULL WHERE author_id = ?`, id); err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	res, err := tx.Exec(`DELETE FROM authors WHERE id = ?`, id)
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	if err := tx.Commit(); err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		back(w, r, "/admin/authors", "not-found")
		return
	}
	back(w, r, "/admin/authors", "deleted")
}

// adminAuthorAssign sets the author of every photo with one EXIF Artist
// value: only photos without an author unless overwrite is ticked.
func (s *Server) adminAuthorAssign(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, formMaxBytes)
	ctx := r.Context()
	artist := r.PostFormValue("artist")
	if artist == "" || len(artist) > 1000 {
		back(w, r, "/admin/authors", "bad-input")
		return
	}
	var author int64
	if v := r.PostFormValue("author"); v == "new" || v == "" {
		name, ok := cleanName(r.PostFormValue("new_name"))
		if !ok {
			back(w, r, "/admin/authors", "name")
			return
		}
		var err error
		if author, err = s.authorByName(ctx, name); err != nil {
			Fail(w, http.StatusInternalServerError, err)
			return
		}
	} else {
		author = formID(r, "author")
		var one int
		if err := s.DB.QueryRowContext(ctx, `SELECT 1 FROM authors WHERE id = ?`, author).Scan(&one); err != nil {
			back(w, r, "/admin/authors", "not-found")
			return
		}
	}
	q := `UPDATE photos SET author_id = ? WHERE exif_artist = ?`
	if r.PostFormValue("overwrite") != "1" {
		q += ` AND author_id IS NULL`
	}
	if _, err := s.DB.ExecContext(ctx, q, author, artist); err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	back(w, r, "/admin/authors", "assigned")
}

// ---- camera clocks ----

type clockRow struct {
	Camera                        string
	Count                         int
	Shift                         int64 // seconds
	ShiftText                     string
	ExifFirst, ExifLast           int64 // unix, 0 = none (for the JS preview)
	ExifFirstText, ExifLastText   string
	TakenFirstText, TakenLastText string
}

const clockFmt = "2006-01-02 15:04:05"

func fmtUnix(t sql.NullInt64) string {
	if !t.Valid {
		return "–"
	}
	return time.Unix(t.Int64, 0).In(events.Bangkok).Format(clockFmt)
}

// formatShift writes seconds as "+HH:MM:SS".
func formatShift(sec int64) string {
	sign := "+"
	if sec < 0 {
		sign, sec = "-", -sec
	}
	return fmt.Sprintf("%s%02d:%02d:%02d", sign, sec/3600, sec/60%60, sec%60)
}

var (
	reHMS = regexp.MustCompile(`^(\d{1,5}):(\d{1,2})(?::(\d{1,2}))?$`)
	reDur = regexp.MustCompile(`^(?:(\d{1,5})d)?(?:(\d{1,6})h)?(?:(\d{1,7})m)?(?:(\d{1,9})s)?$`)
)

const maxShift = 5 * 366 * 24 * 3600

// parseShift reads a clock shift: "+00:15:00", "-1:30", "-90s", "1h30m",
// "+2d", or plain seconds ("-90"). The sign is optional.
func parseShift(v string) (int64, error) {
	v = strings.ReplaceAll(strings.TrimSpace(strings.ToLower(v)), " ", "")
	bad := errors.New("invalid shift")
	sign := int64(1)
	if v != "" && (v[0] == '+' || v[0] == '-') {
		if v[0] == '-' {
			sign = -1
		}
		v = v[1:]
	}
	if v == "" {
		return 0, bad
	}
	num := func(s string) int64 {
		n, _ := strconv.ParseInt(s, 10, 64)
		return n
	}
	var sec int64
	if m := reHMS.FindStringSubmatch(v); m != nil {
		if num(m[2]) > 59 || num(m[3]) > 59 {
			return 0, bad
		}
		sec = num(m[1])*3600 + num(m[2])*60 + num(m[3])
	} else if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		sec = n
	} else if m := reDur.FindStringSubmatch(v); m != nil {
		sec = num(m[1])*86400 + num(m[2])*3600 + num(m[3])*60 + num(m[4])
	} else {
		return 0, bad
	}
	if sec > maxShift {
		return 0, bad
	}
	return sign * sec, nil
}

func (s *Server) adminClocksPage(w http.ResponseWriter, r *http.Request) {
	rows, err := s.DB.QueryContext(r.Context(), `SELECT p.camera, COUNT(*), COALESCE(MAX(t.seconds), 0),
		MIN(p.exif_time), MAX(p.exif_time), MIN(p.taken_at), MAX(p.taken_at)
		FROM photos p LEFT JOIN time_shifts t ON t.camera = p.camera
		GROUP BY p.camera ORDER BY p.camera = '', COUNT(*) DESC, p.camera`)
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	defer rows.Close()
	out := []clockRow{}
	for rows.Next() {
		var c clockRow
		var ef, el, tf, tl sql.NullInt64
		if err := rows.Scan(&c.Camera, &c.Count, &c.Shift, &ef, &el, &tf, &tl); err != nil {
			Fail(w, http.StatusInternalServerError, err)
			return
		}
		c.ShiftText = formatShift(c.Shift)
		c.ExifFirst, c.ExifLast = ef.Int64, el.Int64
		c.ExifFirstText, c.ExifLastText = fmtUnix(ef), fmtUnix(el)
		c.TakenFirstText, c.TakenLastText = fmtUnix(tf), fmtUnix(tl)
		out = append(out, c)
	}
	s.adminPage(w, r, "admin_clocks.html", "Camera clocks", "clocks", out)
}

func (s *Server) adminClockShift(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, formMaxBytes)
	camera := r.PostFormValue("camera")
	sec, err := parseShift(r.PostFormValue("shift"))
	if err != nil {
		back(w, r, "/admin/clocks", "shift")
		return
	}
	switch err := s.setClockShift(r.Context(), camera, sec); {
	case errors.Is(err, sql.ErrNoRows):
		back(w, r, "/admin/clocks", "not-found")
	case err != nil:
		Fail(w, http.StatusInternalServerError, err)
	default:
		back(w, r, "/admin/clocks", "saved")
	}
}

// setClockShift stores a camera's shift and recomputes taken_at from the
// untouched exif_time, in one transaction. Ingest ignores the empty camera
// key, so it cannot have a shift.
func (s *Server) setClockShift(ctx context.Context, camera string, sec int64) error {
	if camera == "" {
		return sql.ErrNoRows
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM photos WHERE camera = ?`, camera).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	if _, err := tx.Exec(`INSERT INTO time_shifts (camera, seconds) VALUES (?, ?) ON CONFLICT(camera) DO UPDATE SET seconds = excluded.seconds`, camera, sec); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE photos SET taken_at = exif_time + ? WHERE camera = ? AND exif_time IS NOT NULL`, sec, camera); err != nil {
		return err
	}
	return tx.Commit()
}

// ---- removal requests ----

type removalPhoto struct {
	ID     string
	Status string // "" = deleted
}

type removalRow struct {
	ID        int64
	Status    string
	Reason    string
	Contact   string // only for pending requests
	Created   string
	Decided   string
	Photos    []removalPhoto
	BadPhotos int // IDs in the request that are not valid
}

type removalsView struct {
	Pending []removalRow
	Closed  []removalRow
}

func requestIDs(raw string) (ok []string, bad int) {
	var ids []string
	if json.Unmarshal([]byte(raw), &ids) != nil {
		return nil, 1
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if !ValidID(id) {
			bad++
		} else if !seen[id] {
			seen[id] = true
			ok = append(ok, id)
		}
	}
	return ok, bad
}

func (s *Server) adminRemovalsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// Contact is only selected for pending requests (closed ones have it cleared anyway).
	rows, err := s.DB.QueryContext(ctx, `SELECT id, status, reason, CASE WHEN status = 'pending' THEN contact ELSE '' END,
		created_at, decided_at, photo_ids FROM removal_requests
		ORDER BY status != 'pending', CASE WHEN status = 'pending' THEN created_at ELSE -COALESCE(decided_at, created_at) END
		LIMIT 500`)
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	var all []removalRow
	for rows.Next() {
		var rr removalRow
		var created int64
		var decided sql.NullInt64
		var raw string
		if err := rows.Scan(&rr.ID, &rr.Status, &rr.Reason, &rr.Contact, &created, &decided, &raw); err != nil {
			rows.Close()
			Fail(w, http.StatusInternalServerError, err)
			return
		}
		rr.Created = fmtUnix(sql.NullInt64{Int64: created, Valid: true})
		if decided.Valid {
			rr.Decided = fmtUnix(decided)
		}
		ids, bad := requestIDs(raw)
		rr.BadPhotos = bad
		for _, id := range ids {
			rr.Photos = append(rr.Photos, removalPhoto{ID: id})
		}
		all = append(all, rr)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	var v removalsView
	for _, rr := range all {
		for i := range rr.Photos {
			err := s.DB.QueryRowContext(ctx, `SELECT status FROM photos WHERE id = ?`, rr.Photos[i].ID).Scan(&rr.Photos[i].Status)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				Fail(w, http.StatusInternalServerError, err)
				return
			}
		}
		if rr.Status == "pending" {
			v.Pending = append(v.Pending, rr)
		} else {
			v.Closed = append(v.Closed, rr)
		}
	}
	s.adminPage(w, r, "admin_removals.html", "Removal requests", "removals", v)
}

var errNotPending = errors.New("request not pending")

func (s *Server) adminRemovalDecide(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, formMaxBytes)
	if err := r.ParseForm(); err != nil {
		back(w, r, "/admin/removals", "bad-input")
		return
	}
	id := formID(r, "id")
	action := r.PostFormValue("action")
	if action != "approve" && action != "reject" {
		back(w, r, "/admin/removals", "bad-input")
		return
	}
	err := s.decideRemoval(r.Context(), id, action == "approve", r.PostForm["photo"])
	switch {
	case errors.Is(err, errNotPending):
		back(w, r, "/admin/removals", "not-found")
	case errors.Is(err, errBadInput):
		back(w, r, "/admin/removals", "none-ticked")
	case err != nil:
		Fail(w, http.StatusInternalServerError, err)
	case action == "approve":
		back(w, r, "/admin/removals", "approved")
	default:
		back(w, r, "/admin/removals", "rejected")
	}
}

var errBadInput = errors.New("bad input")

// decideRemoval closes a pending request. Approve marks the ticked photos
// (only those listed in the request) as removed. Either way the contact is
// cleared and decided_at set.
func (s *Server) decideRemoval(ctx context.Context, id int64, approve bool, ticked []string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw string
	err = tx.QueryRow(`SELECT photo_ids FROM removal_requests WHERE id = ? AND status = 'pending'`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return errNotPending
	}
	if err != nil {
		return err
	}
	status := "rejected"
	if approve {
		status = "approved"
		listed, _ := requestIDs(raw)
		inReq := map[string]bool{}
		for _, p := range listed {
			inReq[p] = true
		}
		var chosen []any
		for _, p := range ticked {
			if inReq[p] {
				chosen = append(chosen, p)
				delete(inReq, p)
			}
		}
		if len(chosen) == 0 {
			return errBadInput
		}
		if _, err := tx.Exec(`UPDATE photos SET status = 'removed' WHERE id IN (`+placeholders(len(chosen))+`)`, chosen...); err != nil {
			return err
		}
	}
	res, err := tx.Exec(`UPDATE removal_requests SET status = ?, contact = '', decided_at = ? WHERE id = ? AND status = 'pending'`, status, time.Now().Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errNotPending
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if approve {
		s.reloadFaces()
	}
	return nil
}
