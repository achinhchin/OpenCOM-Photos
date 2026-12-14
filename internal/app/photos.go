package app

// Shared photo model for every part (Part 1 contract, written before 4–7 start).
//
// Public file URLs (served by Part 4, only for status = 'published'):
//   /p/{id}/400.jpg    small thumbnail
//   /p/{id}/1600.jpg   large view
//   /p/{id}/original   original download (Content-Disposition: attachment)
// Admin file URLs (served by Part 7, any status, admin session required):
//   /admin/p/{id}/400.jpg, /admin/p/{id}/1600.jpg

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/achinhchin/OpenCOM-Photos/internal/events"
)

// Page is the data every full-page template gets.
type Page struct {
	Title string
	Nav   string   // active nav item: "photos", "find", "admin"
	CSS   []string // extra stylesheets under /static/css/, e.g. "gallery.css"
	JS    []string // extra scripts under /static/js/, e.g. "gallery.js"
	Admin bool     // signed-in admin (shows the admin link)
	Data  any      // the page's own data
}

// PhotoJSON is how a photo is sent to the browser (API responses and
// <script type="application/json"> blocks).
type PhotoJSON struct {
	ID        string  `json:"id"`
	W         int     `json:"w"`
	H         int     `json:"h"`
	TakenAt   int64   `json:"t,omitempty"`     // unix seconds, 0 = unknown
	Time      string  `json:"time,omitempty"`  // "15:04" Bangkok
	Event     string  `json:"event,omitempty"` // events ID
	EventName string  `json:"eventName,omitempty"`
	Floor     int     `json:"floor,omitempty"`
	Author    string  `json:"author,omitempty"`
	Status    string  `json:"status,omitempty"` // only filled for admin
	Score     float64 `json:"score,omitempty"`  // face search similarity
}

// PhotoCols is the SELECT list matching ScanPhoto (table alias p, authors a LEFT JOIN).
const PhotoCols = `p.id, p.width, p.height, p.taken_at, p.event, p.floor, COALESCE(a.name, ''), p.status`

// PhotoFrom is the FROM clause matching PhotoCols.
const PhotoFrom = `photos p LEFT JOIN authors a ON a.id = p.author_id`

type scanner interface{ Scan(...any) error }

// ScanPhoto reads one row selected with PhotoCols.
func ScanPhoto(r scanner) (PhotoJSON, error) {
	var p PhotoJSON
	var t sql.NullInt64
	if err := r.Scan(&p.ID, &p.W, &p.H, &t, &p.Event, &p.Floor, &p.Author, &p.Status); err != nil {
		return p, err
	}
	if t.Valid {
		p.TakenAt = t.Int64
		p.Time = time.Unix(t.Int64, 0).In(events.Bangkok).Format("15:04")
	}
	if e, ok := events.ByID(p.Event); ok {
		p.EventName = e.Name
	}
	return p, nil
}

// PublishedPhotos returns the published photos among ids, in the order given.
// Unknown, hidden and removed IDs are skipped.
func (s *Server) PublishedPhotos(ctx context.Context, ids []string) ([]PhotoJSON, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > 500 {
		ids = ids[:500]
	}
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		if ValidID(id) {
			args = append(args, id)
		}
	}
	if len(args) == 0 {
		return nil, nil
	}
	q := `SELECT ` + PhotoCols + ` FROM ` + PhotoFrom + ` WHERE p.status = 'published' AND p.id IN (?` + strings.Repeat(",?", len(args)-1) + `)`
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[string]PhotoJSON{}
	for rows.Next() {
		p, err := ScanPhoto(rows)
		if err != nil {
			return nil, err
		}
		p.Status = ""
		byID[p.ID] = p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]PhotoJSON, 0, len(byID))
	for _, a := range args {
		if p, ok := byID[a.(string)]; ok {
			out = append(out, p)
		}
	}
	return out, nil
}
