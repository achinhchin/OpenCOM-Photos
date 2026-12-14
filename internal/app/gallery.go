package app

// Part 4: Public gallery and API (grid, timeline, filters, files, downloads).
//
// Routes (public, published photos only; anything else is 404):
//
//	GET /                     gallery page (hero, filters, first page of photos)
//	GET /p/{id}/400.jpg       small thumbnail
//	GET /p/{id}/1600.jpg      large view
//	GET /p/{id}/original      original download (attachment)
//	GET /api/photos           filtered, keyset-paged photo list
//	GET /api/facets           counts for the filter bar (cached 30 s)

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/achinhchin/OpenCOM-Photos/internal/events"
	"github.com/achinhchin/OpenCOM-Photos/internal/imgproc"
)

const (
	pageDefault = 60
	pageMax     = 200
	facetTTL    = 30 * time.Second
	histStart   = 8 * 60     // 08:00, minutes after midnight
	histEnd     = 17*60 + 30 // 17:30
	histStep    = 10         // minutes per histogram bar
	maxMulti    = 50         // most values of one repeatable filter (id: pageMax)
	thumbCache  = "public, max-age=604800, immutable"
	origCache   = "public, max-age=86400"
	jpegType    = "image/jpeg"
)

func (s *Server) routesGallery(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", s.handleGallery)
	mux.HandleFunc("GET /p/{id}/400.jpg", s.handleThumb(imgproc.Small))
	mux.HandleFunc("GET /p/{id}/1600.jpg", s.handleThumb(imgproc.Large))
	mux.HandleFunc("GET /p/{id}/original", s.handleOriginal)
	mux.HandleFunc("GET /api/photos", s.handleAPIPhotos)
	mux.HandleFunc("GET /api/facets", s.handleAPIFacets)
}

// ---------- files ----------

// publishedTakenAt returns the photo's capture time if it is published.
// ok is false for unknown, hidden and removed photos.
func (s *Server) publishedTakenAt(ctx context.Context, id string) (t sql.NullInt64, ok bool, err error) {
	if !ValidID(id) {
		return t, false, nil
	}
	err = s.DB.QueryRowContext(ctx, `SELECT taken_at FROM photos WHERE id = ? AND status = 'published'`, id).Scan(&t)
	if errors.Is(err, sql.ErrNoRows) {
		return t, false, nil
	}
	return t, err == nil, err
}

func (s *Server) handleThumb(size int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		_, ok, err := s.publishedTakenAt(r.Context(), id)
		if err != nil {
			Fail(w, http.StatusInternalServerError, err)
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		s.serveJPEG(w, r, s.ThumbPath(id, size), thumbCache)
	}
}

func (s *Server) handleOriginal(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, ok, err := s.publishedTakenAt(r.Context(), id)
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="`+downloadName(id, t)+`"`)
	s.serveJPEG(w, r, s.OriginalPath(id), origCache)
}

// downloadName is OpenCom2026-<HHMM>-<id>.jpg, or OpenCom2026-<id>.jpg when
// the capture time is unknown. Only digits and ValidID characters, so it
// needs no quoting.
func downloadName(id string, t sql.NullInt64) string {
	if !t.Valid {
		return "OpenCom2026-" + id + ".jpg"
	}
	return "OpenCom2026-" + time.Unix(t.Int64, 0).In(events.Bangkok).Format("1504") + "-" + id + ".jpg"
}

// serveJPEG serves a stored file with a fixed type (never sniffed); Range and
// conditional requests are handled by http.ServeContent.
func (s *Server) serveJPEG(w http.ResponseWriter, r *http.Request, path, cache string) {
	f, err := os.Open(path)
	if err != nil {
		log.Printf("gallery: open file: %v", err)
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", jpegType)
	h.Set("Cache-Control", cache)
	h.Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "", st.ModTime(), f)
}

// ---------- filters ----------

// photoFilter is a validated /api/photos query. Every value has been checked
// against a known list or range before it reaches SQL (which is parameterized).
type photoFilter struct {
	From, To int // minutes after midnight on the event day, -1 = not set
	Floors   []int
	Events   []string
	Authors  []int64 // 0 = no author
	IDs      []string
	Places   []string // tree leaves, ORed: an event ID, or "rest:N" (floor N, none of its events; N=0: no floor)
	Limit    int
	Cursor   *cursor
}

type cursor struct {
	Taken sql.NullInt64
	ID    string
}

var errBadParam = errors.New("bad parameter")

// parseFilter validates the query. Empty values count as not set.
func parseFilter(q url.Values) (photoFilter, error) {
	f := photoFilter{From: -1, To: -1, Limit: pageDefault}
	var err error
	if f.From, err = parseClock(q.Get("from")); err != nil {
		return f, err
	}
	if f.To, err = parseClock(q.Get("to")); err != nil {
		return f, err
	}
	if f.From >= 0 && f.To >= 0 && f.From >= f.To {
		return f, errBadParam
	}
	vals := func(k string, max int) ([]string, error) {
		var out []string
		seen := map[string]bool{}
		for _, v := range q[k] {
			if v == "" || seen[v] {
				continue
			}
			seen[v] = true
			out = append(out, v)
		}
		if len(out) > max {
			return nil, errBadParam
		}
		return out, nil
	}
	fl, err := vals("floor", maxMulti)
	if err != nil {
		return f, err
	}
	for _, v := range fl {
		n, err := strconv.Atoi(v)
		if err != nil || !events.ValidFloor(n) || strconv.Itoa(n) != v {
			return f, errBadParam
		}
		f.Floors = append(f.Floors, n)
	}
	ev, err := vals("event", maxMulti)
	if err != nil {
		return f, err
	}
	for _, v := range ev {
		if _, ok := events.ByID(v); !ok {
			return f, errBadParam
		}
		f.Events = append(f.Events, v)
	}
	au, err := vals("author", maxMulti)
	if err != nil {
		return f, err
	}
	for _, v := range au {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 || strconv.FormatInt(n, 10) != v {
			return f, errBadParam
		}
		f.Authors = append(f.Authors, n)
	}
	pl, err := vals("place", maxMulti)
	if err != nil {
		return f, err
	}
	for _, v := range pl {
		if _, ok := events.ByID(v); ok {
			f.Places = append(f.Places, v)
			continue
		}
		n, err := strconv.Atoi(strings.TrimPrefix(v, "rest:"))
		if !strings.HasPrefix(v, "rest:") || err != nil || (n != 0 && !events.ValidFloor(n)) || "rest:"+strconv.Itoa(n) != v {
			return f, errBadParam
		}
		f.Places = append(f.Places, v)
	}
	ids, err := vals("id", pageMax)
	if err != nil {
		return f, err
	}
	for _, v := range ids {
		if !ValidID(v) {
			return f, errBadParam
		}
		f.IDs = append(f.IDs, v)
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > pageMax {
			return f, errBadParam
		}
		f.Limit = n
	}
	if v := q.Get("cursor"); v != "" {
		c, err := decodeCursor(v)
		if err != nil {
			return f, err
		}
		f.Cursor = &c
	}
	return f, nil
}

// parseClock reads "HH:MM" (00:00–23:59) as minutes after midnight; "" = -1.
func parseClock(v string) (int, error) {
	if v == "" {
		return -1, nil
	}
	if len(v) != 5 || v[2] != ':' {
		return 0, errBadParam
	}
	for _, i := range []int{0, 1, 3, 4} {
		if v[i] < '0' || v[i] > '9' {
			return 0, errBadParam
		}
	}
	h := int(v[0]-'0')*10 + int(v[1]-'0')
	m := int(v[3]-'0')*10 + int(v[4]-'0')
	if h > 23 || m > 59 {
		return 0, errBadParam
	}
	return h*60 + m, nil
}

// The cursor is base64url("<taken_at or empty>|<id>") of the last photo sent.
func encodeCursor(p PhotoJSON) string {
	t := ""
	if p.TakenAt != 0 {
		t = strconv.FormatInt(p.TakenAt, 10)
	}
	return base64.RawURLEncoding.EncodeToString([]byte(t + "|" + p.ID))
}

func decodeCursor(v string) (cursor, error) {
	var c cursor
	if len(v) > 64 {
		return c, errBadParam
	}
	b, err := base64.RawURLEncoding.DecodeString(v)
	if err != nil {
		return c, errBadParam
	}
	t, id, ok := strings.Cut(string(b), "|")
	if !ok || !ValidID(id) {
		return c, errBadParam
	}
	c.ID = id
	if t != "" {
		n, err := strconv.ParseInt(t, 10, 64)
		if err != nil || strconv.FormatInt(n, 10) != t {
			return c, errBadParam
		}
		c.Taken = sql.NullInt64{Int64: n, Valid: true}
	}
	return c, nil
}

// where builds the WHERE clause (always starting with the published check)
// and its arguments. The cursor is left out when withCursor is false.
func (f photoFilter) where(withCursor bool) (string, []any) {
	var b strings.Builder
	var args []any
	b.WriteString(`p.status = 'published'`)
	in := func(col string, n int) {
		b.WriteString(` AND ` + col + ` IN (?` + strings.Repeat(",?", n-1) + `)`)
	}
	if f.From >= 0 || f.To >= 0 {
		lo, hi := 0, 24*60
		if f.From >= 0 {
			lo = f.From
		}
		if f.To >= 0 {
			hi = f.To
		}
		// Comparisons drop photos with unknown time (NULL).
		b.WriteString(` AND p.taken_at >= ? AND p.taken_at < ?`)
		args = append(args, events.Day.Add(time.Duration(lo)*time.Minute).Unix(), events.Day.Add(time.Duration(hi)*time.Minute).Unix())
	}
	if len(f.Floors) > 0 {
		in("p.floor", len(f.Floors))
		for _, v := range f.Floors {
			args = append(args, v)
		}
	}
	if len(f.Events) > 0 {
		in("p.event", len(f.Events))
		for _, v := range f.Events {
			args = append(args, v)
		}
	}
	if len(f.Authors) > 0 {
		var ids []any
		none := false
		for _, v := range f.Authors {
			if v == 0 {
				none = true
			} else {
				ids = append(ids, v)
			}
		}
		var parts []string
		if len(ids) > 0 {
			parts = append(parts, `p.author_id IN (?`+strings.Repeat(",?", len(ids)-1)+`)`)
			args = append(args, ids...)
		}
		if none {
			parts = append(parts, `p.author_id IS NULL`)
		}
		b.WriteString(` AND (` + strings.Join(parts, " OR ") + `)`)
	}
	if len(f.Places) > 0 {
		// Tree selection: leaves are ORed, so "all of Floor 5" + "Stage #1" works.
		var parts []string
		for _, v := range f.Places {
			if !strings.HasPrefix(v, "rest:") {
				parts = append(parts, `p.event = ?`)
				args = append(args, v)
				continue
			}
			n, _ := strconv.Atoi(strings.TrimPrefix(v, "rest:"))
			own := floorEvents(n)
			if n == 0 { // "not tagged yet": no floor and no event
				parts = append(parts, `(p.floor = 0 AND p.event = '')`)
				continue
			}
			if len(own) == 0 {
				parts = append(parts, `p.floor = ?`)
				args = append(args, n)
				continue
			}
			parts = append(parts, `(p.floor = ? AND p.event NOT IN (?`+strings.Repeat(",?", len(own)-1)+`))`)
			args = append(args, n)
			for _, e := range own {
				args = append(args, e)
			}
		}
		b.WriteString(` AND (` + strings.Join(parts, " OR ") + `)`)
	}
	if len(f.IDs) > 0 {
		in("p.id", len(f.IDs))
		for _, v := range f.IDs {
			args = append(args, v)
		}
	}
	if withCursor && f.Cursor != nil {
		// Order: taken_at ascending with NULL last, then id.
		if f.Cursor.Taken.Valid {
			b.WriteString(` AND (p.taken_at IS NULL OR p.taken_at > ? OR (p.taken_at = ? AND p.id > ?))`)
			args = append(args, f.Cursor.Taken.Int64, f.Cursor.Taken.Int64, f.Cursor.ID)
		} else {
			b.WriteString(` AND p.taken_at IS NULL AND p.id > ?`)
			args = append(args, f.Cursor.ID)
		}
	}
	return b.String(), args
}

// photoPage is the /api/photos response.
type photoPage struct {
	Photos []PhotoJSON `json:"photos"`
	Next   string      `json:"next"`
	Total  int         `json:"total"`
}

func (s *Server) queryPhotos(ctx context.Context, f photoFilter) (photoPage, error) {
	page := photoPage{Photos: []PhotoJSON{}}
	w, args := f.where(false)
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM photos p WHERE `+w, args...).Scan(&page.Total); err != nil {
		return page, err
	}
	w, args = f.where(true)
	q := `SELECT ` + PhotoCols + ` FROM ` + PhotoFrom + ` WHERE ` + w +
		` ORDER BY p.taken_at IS NULL, p.taken_at, p.id LIMIT ?`
	rows, err := s.DB.QueryContext(ctx, q, append(args, f.Limit+1)...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		p, err := ScanPhoto(rows)
		if err != nil {
			return page, err
		}
		p.Status = ""
		page.Photos = append(page.Photos, p)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(page.Photos) > f.Limit {
		page.Photos = page.Photos[:f.Limit]
		page.Next = encodeCursor(page.Photos[f.Limit-1])
	}
	return page, nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("gallery: write json: %v", err)
	}
}

func (s *Server) handleAPIPhotos(w http.ResponseWriter, r *http.Request) {
	f, err := parseFilter(r.URL.Query())
	if err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	page, err := s.queryPhotos(r.Context(), f)
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, page)
}

// ---------- facets ----------

type floorFacet struct {
	Floor int `json:"floor"`
	Count int `json:"count"`
}

type eventFacet struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Floor int    `json:"floor"`
	Start string `json:"start"`
	End   string `json:"end"`
	Count int    `json:"count"`
}

type authorFacet struct {
	ID    int64  `json:"id"` // 0 = no author assigned
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// floorEvents returns the IDs of the scheduled events on floor n (none for 0).
func floorEvents(n int) []string {
	var out []string
	for _, e := range events.All {
		if n != 0 && e.Floor == n {
			out = append(out, e.ID)
		}
	}
	return out
}

// restFacet counts photos on a floor without one of that floor's events
// (floor 0: no floor yet), matching the place=rest:N filter.
type restFacet struct {
	Floor int `json:"floor"`
	Count int `json:"count"`
}

type histBar struct {
	T     string `json:"t"`
	Count int    `json:"count"`
}

type facets struct {
	Total   int           `json:"total"`
	Floors  []floorFacet  `json:"floors"`
	Events  []eventFacet  `json:"events"`
	Authors []authorFacet `json:"authors"`
	Hist    []histBar     `json:"hist"`
	Rest    []restFacet   `json:"rest"`
	Minutes []int         `json:"minutes"` // photos per minute from 08:00 (zoomable timeline)
	Start   string        `json:"start"`   // "08:00", first minute of Minutes
}

// facetCache holds one cached facets value per Server (tests make several).
var facetCache = struct {
	sync.Mutex
	m map[*Server]facetEntry
}{m: map[*Server]facetEntry{}}

type facetEntry struct {
	at time.Time
	v  facets
}

// Facets returns the published-photo counts, cached in memory for 30 s.
func (s *Server) Facets(ctx context.Context) (facets, error) {
	facetCache.Lock()
	e, ok := facetCache.m[s]
	facetCache.Unlock()
	if ok && time.Since(e.at) < facetTTL {
		return e.v, nil
	}
	v, err := s.computeFacets(ctx)
	if err != nil {
		return v, err
	}
	facetCache.Lock()
	facetCache.m[s] = facetEntry{at: time.Now(), v: v}
	facetCache.Unlock()
	return v, nil
}

func (s *Server) computeFacets(ctx context.Context) (facets, error) {
	var f facets
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM photos WHERE status = 'published'`).Scan(&f.Total); err != nil {
		return f, err
	}

	floorN := map[int]int{}
	if err := eachRow(ctx, s.DB, `SELECT floor, COUNT(*) FROM photos WHERE status = 'published' GROUP BY floor`, nil, func(r *sql.Rows) error {
		var fl, n int
		if err := r.Scan(&fl, &n); err != nil {
			return err
		}
		floorN[fl] = n
		return nil
	}); err != nil {
		return f, err
	}
	for _, fl := range events.Floors {
		f.Floors = append(f.Floors, floorFacet{fl, floorN[fl]})
	}

	eventN := map[string]int{}
	if err := eachRow(ctx, s.DB, `SELECT event, COUNT(*) FROM photos WHERE status = 'published' GROUP BY event`, nil, func(r *sql.Rows) error {
		var ev string
		var n int
		if err := r.Scan(&ev, &n); err != nil {
			return err
		}
		eventN[ev] = n
		return nil
	}); err != nil {
		return f, err
	}
	for _, e := range events.All {
		f.Events = append(f.Events, eventFacet{e.ID, e.Name, e.Floor, e.Start, e.End, eventN[e.ID]})
	}

	f.Authors = []authorFacet{}
	if err := eachRow(ctx, s.DB, `SELECT COALESCE(a.id, 0), COALESCE(a.name, ''), COUNT(*) FROM `+PhotoFrom+`
		WHERE p.status = 'published' GROUP BY a.id ORDER BY a.id IS NULL, a.name`, nil, func(r *sql.Rows) error {
		var a authorFacet
		if err := r.Scan(&a.ID, &a.Name, &a.Count); err != nil {
			return err
		}
		f.Authors = append(f.Authors, a)
		return nil
	}); err != nil {
		return f, err
	}

	f.Rest = []restFacet{}
	for _, fl := range append([]int{0}, events.Floors...) {
		q, args := photoFilter{Places: []string{"rest:" + strconv.Itoa(fl)}, From: -1, To: -1}.where(false)
		var n int
		if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM photos p WHERE `+q, args...).Scan(&n); err != nil {
			return f, err
		}
		f.Rest = append(f.Rest, restFacet{fl, n})
	}

	start := events.Day.Add(histStart * time.Minute).Unix()
	f.Start = fmt.Sprintf("%02d:%02d", histStart/60, histStart%60)
	f.Minutes = make([]int, histEnd-histStart)
	if err := eachRow(ctx, s.DB, `SELECT (taken_at - ?) / 60, COUNT(*) FROM photos
		WHERE status = 'published' AND taken_at >= ? AND taken_at < ? GROUP BY 1`,
		[]any{start, start, events.Day.Add(histEnd * time.Minute).Unix()}, func(r *sql.Rows) error {
			var i, n int
			if err := r.Scan(&i, &n); err != nil {
				return err
			}
			if i >= 0 && i < len(f.Minutes) {
				f.Minutes[i] = n
			}
			return nil
		}); err != nil {
		return f, err
	}

	start = events.Day.Add(histStart * time.Minute).Unix()
	end := events.Day.Add(histEnd * time.Minute).Unix()
	bins := make([]int, (histEnd-histStart)/histStep)
	if err := eachRow(ctx, s.DB, `SELECT (taken_at - ?) / ?, COUNT(*) FROM photos
		WHERE status = 'published' AND taken_at >= ? AND taken_at < ? GROUP BY 1`,
		[]any{start, histStep * 60, start, end}, func(r *sql.Rows) error {
			var i, n int
			if err := r.Scan(&i, &n); err != nil {
				return err
			}
			if i >= 0 && i < len(bins) {
				bins[i] = n
			}
			return nil
		}); err != nil {
		return f, err
	}
	for i, n := range bins {
		m := histStart + i*histStep
		f.Hist = append(f.Hist, histBar{fmt.Sprintf("%02d:%02d", m/60, m%60), n})
	}
	return f, nil
}

func eachRow(ctx context.Context, d *sql.DB, q string, args []any, fn func(*sql.Rows) error) error {
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (s *Server) handleAPIFacets(w http.ResponseWriter, r *http.Request) {
	f, err := s.Facets(r.Context())
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, f)
}

// ---------- page ----------

// galleryBoot is embedded as JSON in the page for gallery.js.
type galleryBoot struct {
	Facets facets    `json:"facets"`
	Page   photoPage `json:"page"`
}

// galleryData is the template data for gallery/index.html.
type galleryData struct {
	Total   int         // all published photos
	Photos  []PhotoJSON // first page (with the URL's filters)
	NextURL string      // "/?…&cursor=…" for the no-JS "more" link
	Boot    galleryBoot
}

func (s *Server) handleGallery(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	fc, err := s.Facets(ctx)
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	// Filters in the URL (shared links) apply to the first page too. Invalid
	// ones are ignored here so the page still works; the API rejects them.
	q := r.URL.Query()
	f, err := parseFilter(q)
	if err != nil {
		f = photoFilter{From: -1, To: -1}
		q = url.Values{}
	}
	f.Limit = pageDefault
	f.IDs = nil
	page, err := s.queryPhotos(ctx, f)
	if err != nil {
		Fail(w, http.StatusInternalServerError, err)
		return
	}
	d := galleryData{
		Total:  fc.Total,
		Photos: page.Photos,
		Boot:   galleryBoot{Facets: fc, Page: page},
	}
	if page.Next != "" {
		q.Set("cursor", page.Next)
		q.Del("id")
		q.Del("limit")
		d.NextURL = "/?" + q.Encode()
	}
	s.Render(w, "index.html", Page{
		Nav:  "photos",
		CSS:  []string{"gallery.css"},
		JS:   []string{"removal.js", "gallery.js"},
		Data: d,
	})
}
