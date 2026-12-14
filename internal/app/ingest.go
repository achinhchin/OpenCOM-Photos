package app

// Part 2: Ingest and storage (upload, EXIF, thumbnails, face queue).

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/achinhchin/OpenCOM-Photos/internal/events"
	"github.com/achinhchin/OpenCOM-Photos/internal/exif"
	"github.com/achinhchin/OpenCOM-Photos/internal/imgproc"
)

// MaxUploadBytes is the largest photo accepted (also use it for
// http.MaxBytesReader in upload handlers). A var so tests can lower it.
var MaxUploadBytes int64 = 40 << 20

var ErrTooBig = errors.New("file is larger than 40 MB")

// processMu lets only one photo be decoded/resized at a time, so parallel
// uploads never hold several 60 MP images in memory.
var processMu sync.Mutex

// faceKick wakes the face indexing loop after an upload.
var faceKick = make(chan struct{}, 1)

// KickFaces wakes the face indexing loop (non-blocking).
func KickFaces() {
	select {
	case faceKick <- struct{}{}:
	default:
	}
}

// CameraKey is the per-camera key stored in photos.camera and used as
// time_shifts.camera: Make + " " + Model, plus " #" + serial when present.
func CameraKey(mk, model, serial string) string {
	k := strings.TrimSpace(strings.TrimSpace(mk) + " " + strings.TrimSpace(model))
	if serial != "" {
		k += " #" + serial
	}
	return k
}

// OriginalPath is where a photo's original is stored (id must be ValidID).
func (s *Server) OriginalPath(id string) string {
	return filepath.Join(s.Cfg.DataDir, "photos", id+".jpg")
}

// ThumbPath is where a photo's thumbnail of the given long side is stored.
func (s *Server) ThumbPath(id string, size int) string {
	return filepath.Join(s.Cfg.DataDir, "thumbs", fmt.Sprintf("%s_%d.jpg", id, size))
}

// ValidID reports whether id has the shape NewID produces (16 x [a-z2-7]),
// so it is safe to use in a file path.
func ValidID(id string) bool {
	if len(id) != 16 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'a' && c <= 'z') && !(c >= '2' && c <= '7') {
			return false
		}
	}
	return true
}

// Ingest stores one uploaded JPEG: the original unchanged, two thumbnails and
// a published DB row queued for face indexing. A file whose sha256 is already
// stored is not stored again: the existing id is returned with dup = true.
// origName is kept only as a DB field, never used as a path.
func (s *Server) Ingest(ctx context.Context, r io.Reader, origName string) (id string, dup bool, err error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxUploadBytes+1))
	if err != nil {
		return "", false, fmt.Errorf("read upload: %w", err)
	}
	if int64(len(data)) > MaxUploadBytes {
		return "", false, ErrTooBig
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	if id, ok, err := s.photoBySHA(ctx, hash); err != nil || ok {
		return id, ok, err
	}

	cfg, err := imgproc.Check(data)
	if err != nil {
		return "", false, err
	}
	info, err := exif.Parse(data)
	if err != nil {
		info = &exif.Info{Orientation: 1} // no or broken EXIF: still a valid photo
	}
	camera := CameraKey(info.Make, info.Model, info.BodySerialNumber)
	var takenAt, exifTime sql.NullInt64
	if t, ok := info.TakenAt(events.Bangkok); ok {
		exifTime = sql.NullInt64{Int64: t.Unix(), Valid: true}
		var shift int64
		if camera != "" {
			err := s.DB.QueryRowContext(ctx, `SELECT seconds FROM time_shifts WHERE camera = ?`, camera).Scan(&shift)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return "", false, fmt.Errorf("time shift: %w", err)
			}
		}
		takenAt = sql.NullInt64{Int64: t.Unix() + shift, Valid: true}
	}
	w, h := imgproc.OrientedSize(cfg.Width, cfg.Height, info.Orientation)

	for _, d := range []string{"photos", "thumbs"} {
		if err := os.MkdirAll(filepath.Join(s.Cfg.DataDir, d), 0o700); err != nil {
			return "", false, err
		}
	}
	id = NewID()
	paths := []string{s.OriginalPath(id), s.ThumbPath(id, imgproc.Large), s.ThumbPath(id, imgproc.Small)}
	stored := false
	defer func() {
		if !stored {
			for _, p := range paths {
				os.Remove(p)
			}
		}
	}()
	if err := s.makeThumbs(data, info.Orientation, paths[1], paths[2]); err != nil {
		return "", false, err
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if err := imgproc.WriteFile(paths[0], data); err != nil {
		return "", false, fmt.Errorf("write original: %w", err)
	}

	_, err = s.DB.ExecContext(ctx, `INSERT INTO photos
		(id, file, orig_name, sha256, taken_at, exif_time, width, height, bytes, exif_artist, camera, event, floor, status, faces_done, uploaded_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', 0, 'published',
			-- face data deleted by the admin (faces_done = 2): keep new photos unindexed too
			(SELECT CASE WHEN EXISTS (SELECT 1 FROM photos WHERE faces_done = 2) THEN 2 ELSE 0 END), ?)`,
		id, "photos/"+id+".jpg", exif.Clean(origName), hash, takenAt, exifTime, w, h, len(data),
		info.Artist, camera, time.Now().Unix())
	if err != nil {
		// Same file stored concurrently: report it as a duplicate.
		if old, ok, err2 := s.photoBySHA(context.WithoutCancel(ctx), hash); err2 == nil && ok {
			return old, true, nil
		}
		return "", false, fmt.Errorf("insert photo: %w", err)
	}
	stored = true
	KickFaces()
	return id, false, nil
}

func (s *Server) photoBySHA(ctx context.Context, hash string) (string, bool, error) {
	var id string
	err := s.DB.QueryRowContext(ctx, `SELECT id FROM photos WHERE sha256 = ?`, hash).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("dedupe: %w", err)
	}
	return id, true, nil
}

func (s *Server) makeThumbs(data []byte, orientation int, large, small string) error {
	processMu.Lock()
	defer processMu.Unlock()
	img, err := imgproc.Decode(data)
	if err != nil {
		return err
	}
	l, sm := imgproc.Thumbnails(img, orientation)
	if err := imgproc.WriteJPEG(large, l); err != nil {
		return fmt.Errorf("write thumb: %w", err)
	}
	if err := imgproc.WriteJPEG(small, sm); err != nil {
		return fmt.Errorf("write thumb: %w", err)
	}
	return nil
}

// DeletePhoto removes a photo for good: its row (faces cascade), original and
// thumbnails, then rebuilds the face index. sql.ErrNoRows if id is unknown.
func (s *Server) DeletePhoto(id string) error {
	if !ValidID(id) {
		return sql.ErrNoRows
	}
	res, err := s.DB.Exec(`DELETE FROM photos WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	var firstErr error
	for _, p := range []string{s.OriginalPath(id), s.ThumbPath(id, imgproc.Large), s.ThumbPath(id, imgproc.Small)} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
	}
	if s.Faces != nil {
		if err := s.Faces.Reload(s.DB); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ---- face indexing queue ----

func init() {
	startHooks = append(startHooks, (*Server).faceLoop)
}

var (
	faceIdle  = 5 * time.Second  // queue empty: poll again (cmd/import can't kick us)
	faceRetry = 10 * time.Second // worker down: try again later
)

// faceLoop indexes photos with faces_done = 0, oldest first, one at a time.
func (s *Server) faceLoop(ctx context.Context) {
	if s.Face == nil {
		return
	}
	for {
		wait, err := s.indexNext(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Printf("face queue: %v", err)
		}
		if wait == 0 {
			continue
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-faceKick:
			t.Stop()
		case <-t.C:
		}
	}
}

// indexNext processes the oldest queued photo. It returns how long to wait
// before the next call (0 = go on at once).
func (s *Server) indexNext(ctx context.Context) (time.Duration, error) {
	var id string
	err := s.DB.QueryRowContext(ctx, `SELECT id FROM photos WHERE faces_done = 0 ORDER BY uploaded_at, rowid LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return faceIdle, nil
	}
	if err != nil {
		return faceRetry, err
	}
	fail := func(reason string) (time.Duration, error) {
		if ctx.Err() != nil {
			return 0, nil
		}
		if _, err := s.DB.Exec(`UPDATE photos SET faces_done = -1 WHERE id = ? AND faces_done = 0`, id); err != nil {
			return faceRetry, err
		}
		return 0, fmt.Errorf("photo %s: %s", id, reason) // id only: no bytes, no worker text
	}
	if !ValidID(id) {
		return fail("bad id")
	}
	data, err := os.ReadFile(s.OriginalPath(id))
	if err != nil {
		return fail("cannot read original")
	}
	res, err := s.Face.Embed(ctx, data, 1920)
	if ctx.Err() != nil {
		return 0, nil
	}
	if errors.Is(err, ErrWorkerDown) {
		return faceRetry, nil
	}
	if err != nil {
		return fail("worker error")
	}
	for _, f := range res.Faces {
		if len(f.Emb) != EmbDim {
			return fail("bad embedding")
		}
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return faceRetry, err
	}
	defer tx.Rollback()
	var status string
	err = tx.QueryRow(`SELECT status FROM photos WHERE id = ? AND faces_done = 0`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil // deleted or handled meanwhile
	}
	if err != nil {
		return faceRetry, err
	}
	for _, f := range res.Faces {
		if _, err := tx.Exec(`INSERT INTO faces (photo_id, x, y, w, h, score, emb) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			id, f.Box[0], f.Box[1], f.Box[2], f.Box[3], f.Score, EncodeEmb(f.Emb)); err != nil {
			return faceRetry, fmt.Errorf("photo %s: insert faces: %w", id, err)
		}
	}
	if _, err := tx.Exec(`UPDATE photos SET faces_done = 1 WHERE id = ?`, id); err != nil {
		return faceRetry, err
	}
	if err := tx.Commit(); err != nil {
		return faceRetry, err
	}
	if status == "published" && s.Faces != nil {
		s.Faces.Add(id, res.Faces)
	}
	return 0, nil
}
