package app

// Part 5: Face search (selfie upload).
//
// The selfie and its embedding live only in local variables of handleFind:
// never written to disk, the DB or the log, and dropped after the response.
// The log gets status, result count and time only.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image/jpeg"
	"io"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/achinhchin/OpenCOM-Photos/internal/exif"
	"github.com/achinhchin/OpenCOM-Photos/internal/imgproc"
)

const (
	findMaxBytes  = 8 << 20 // whole request body
	findMaxSide   = 1280    // long side sent to the worker
	findLimit     = 100     // most photos returned
	findTimeout   = 60 * time.Second
	findMaxFaceIx = 64 // highest accepted face index
)

// findLimiter: 10 searches per minute per IP (protects the CPU-bound worker).
// A var so tests can replace it.
var findLimiter = NewRateLimiter(10, time.Minute)

var errFindTooBig = errors.New("selfie too large")

func (s *Server) routesFaceSearch(mux *http.ServeMux) {
	mux.HandleFunc("GET /find", s.handleFindPage)
	mux.HandleFunc("POST /api/find", s.handleFind)
}

func (s *Server) handleFindPage(w http.ResponseWriter, r *http.Request) {
	s.Render(w, "find.html", Page{Title: "ค้นหาด้วยใบหน้า", Nav: "find", CSS: []string{"find.css"}, JS: []string{"removal.js", "find.js"}})
}

// findJSON sends v as JSON with Cache-Control: no-store.
func findJSON(w http.ResponseWriter, code int, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

type findErr struct {
	Error string       `json:"error"`
	Faces [][4]float64 `json:"faces,omitempty"` // boxes for many_faces, worker order
}

type findResult struct {
	Photos    []PhotoJSON `json:"photos"`
	Threshold float64     `json:"threshold"`
}

func (s *Server) handleFind(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	status, count := http.StatusOK, 0
	defer func() {
		log.Printf("find: %d, %d photos, %d ms", status, count, time.Since(start).Milliseconds())
	}()
	fail := func(code int, e findErr) {
		status = code
		findJSON(w, code, e)
	}

	if !SameOrigin(r) {
		fail(http.StatusForbidden, findErr{Error: "origin"})
		return
	}
	if !findLimiter.Allow(ClientIP(r)) {
		w.Header().Set("Retry-After", "60")
		fail(http.StatusTooManyRequests, findErr{Error: "rate_limit"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, findMaxBytes)
	selfie, faceIx, err := readFindForm(r)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) || errors.Is(err, errFindTooBig) {
			fail(http.StatusRequestEntityTooLarge, findErr{Error: "too_large"})
		} else {
			fail(http.StatusBadRequest, findErr{Error: "bad_request"})
		}
		return
	}
	cfg, err := imgproc.Check(selfie)
	switch {
	case errors.Is(err, imgproc.ErrNotJPEG):
		fail(http.StatusBadRequest, findErr{Error: "not_jpeg"})
		return
	case errors.Is(err, imgproc.ErrTooLarge):
		fail(http.StatusRequestEntityTooLarge, findErr{Error: "too_large"})
		return
	case err != nil:
		fail(http.StatusBadRequest, findErr{Error: "bad_image"})
		return
	}
	if max(cfg.Width, cfg.Height) > findMaxSide {
		if selfie, err = shrinkSelfie(selfie); err != nil {
			fail(http.StatusBadRequest, findErr{Error: "bad_image"})
			return
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), findTimeout)
	defer cancel()
	res, err := s.Face.Embed(ctx, selfie, findMaxSide)
	selfie = nil
	if err != nil {
		if errors.Is(err, ErrWorkerDown) {
			fail(http.StatusServiceUnavailable, findErr{Error: "busy"})
		} else { // worker rejected the image or answered badly
			fail(http.StatusBadRequest, findErr{Error: "bad_image"})
		}
		return
	}

	face, code := pickFace(res.Faces, faceIx)
	if code != "" {
		e := findErr{Error: code}
		if code == "many_faces" {
			for _, f := range res.Faces {
				e.Faces = append(e.Faces, f.Box)
			}
		}
		fail(http.StatusUnprocessableEntity, e)
		return
	}

	t := s.Cfg.MatchThreshold
	matches := s.Faces.Search(face.Emb, t, findLimit)
	ids := make([]string, len(matches))
	score := make(map[string]float64, len(matches))
	for i, m := range matches {
		ids[i] = m.PhotoID
		score[m.PhotoID] = m.Score
	}
	photos, err := s.PublishedPhotos(r.Context(), ids)
	if err != nil {
		log.Printf("find: photos query: %v", err)
		fail(http.StatusInternalServerError, findErr{Error: "server"})
		return
	}
	if photos == nil {
		photos = []PhotoJSON{}
	}
	for i := range photos {
		photos[i].Score = score[photos[i].ID]
	}
	count = len(photos)
	findJSON(w, http.StatusOK, findResult{Photos: photos, Threshold: t})
}

// readFindForm reads the multipart body in memory only (never
// ParseMultipartForm, which may spill to disk): the "selfie" file and the
// optional "face" index (-1 when absent). Parts may come in any order.
func readFindForm(r *http.Request) (selfie []byte, face int, err error) {
	face = -1
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, 0, err
	}
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, err
		}
		switch p.FormName() {
		case "selfie":
			if selfie != nil {
				return nil, 0, errors.New("two selfies")
			}
			b, err := io.ReadAll(io.LimitReader(p, findMaxBytes+1))
			if err != nil {
				return nil, 0, err
			}
			if len(b) > findMaxBytes {
				return nil, 0, errFindTooBig
			}
			selfie = b
		case "face":
			b, err := io.ReadAll(io.LimitReader(p, 8))
			if err != nil {
				return nil, 0, err
			}
			n, err := strconv.Atoi(string(b))
			if err != nil || n < 0 || n > findMaxFaceIx {
				return nil, 0, errors.New("bad face index")
			}
			face = n
		default: // unknown part: drain it (the body limit still applies)
			if _, err := io.Copy(io.Discard, p); err != nil {
				return nil, 0, err
			}
		}
		p.Close()
	}
	if selfie == nil {
		return nil, 0, errors.New("no selfie")
	}
	return selfie, face, nil
}

// shrinkSelfie downscales to findMaxSide in memory. It applies the EXIF
// orientation itself, because the re-encoded JPEG carries no EXIF for the
// worker to read.
func shrinkSelfie(b []byte) ([]byte, error) {
	o := 1
	if info, err := exif.Parse(b); err == nil {
		o = info.Orientation
	}
	processMu.Lock() // one large decode at a time (shared with ingest)
	defer processMu.Unlock()
	img, err := imgproc.Decode(b)
	if err != nil {
		return nil, err
	}
	small := imgproc.Orient(imgproc.Fit(img, findMaxSide), o)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, small, &jpeg.Options{Quality: 90}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// pickFace chooses the face to search with. ix >= 0 is the user's pick (in
// worker order). Otherwise a single face is used, and among several the
// largest wins if its area is at least twice the next one's. A non-empty
// code is the error to send: "no_face", "many_faces" or "bad_face".
func pickFace(faces []Face, ix int) (*Face, string) {
	if len(faces) == 0 {
		return nil, "no_face"
	}
	if ix >= 0 {
		if ix >= len(faces) {
			return nil, "bad_face"
		}
		return &faces[ix], ""
	}
	if len(faces) == 1 {
		return &faces[0], ""
	}
	area := func(i int) float64 { return faces[i].Box[2] * faces[i].Box[3] }
	best, second := -1, -1
	for i := range faces {
		switch {
		case best < 0 || area(i) > area(best):
			best, second = i, best
		case second < 0 || area(i) > area(second):
			second = i
		}
	}
	if area(best) >= 2*area(second) {
		return &faces[best], ""
	}
	return nil, "many_faces"
}
