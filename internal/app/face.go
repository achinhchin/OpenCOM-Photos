package app

// Face worker client and in-memory face index. Shared by Part 2 (indexing
// queue) and Part 5 (selfie search). Protocol: docs/WORKER_PROTOCOL.md.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"
)

const EmbDim = 512

type Face struct {
	Box   [4]float64 `json:"box"` // x, y, w, h as 0..1 of the oriented image
	Score float64    `json:"score"`
	Emb   []float32  `json:"-"`
	Emb64 string     `json:"emb"`
}

type EmbedResult struct {
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Faces  []Face `json:"faces"`
}

// ErrWorkerDown means the face worker isn't running or not ready.
var ErrWorkerDown = errors.New("face worker unavailable")

type FaceClient struct {
	sem  chan struct{} // one request at a time (see protocol); a channel so waiting honours ctx
	http *http.Client
}

func NewFaceClient(sock string) *FaceClient {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}
	return &FaceClient{sem: make(chan struct{}, 1), http: &http.Client{Transport: tr, Timeout: 2 * time.Minute}}
}

// Healthy reports whether the worker answers /health.
func (c *FaceClient) Healthy() bool {
	resp, err := c.http.Get("http://worker/health")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == 200
}

// Embed sends one JPEG and returns the faces found. maxSide 0 = worker default.
func (c *FaceClient) Embed(ctx context.Context, jpeg []byte, maxSide int) (*EmbedResult, error) {
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: %v", ErrWorkerDown, ctx.Err())
	}
	url := "http://worker/embed"
	if maxSide > 0 {
		url += "?max_side=" + strconv.Itoa(maxSide)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(jpeg))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "image/jpeg")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrWorkerDown, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("worker %d: %.200s", resp.StatusCode, body)
	}
	var out EmbedResult
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("worker json: %w", err)
	}
	for i := range out.Faces {
		raw, err := base64.StdEncoding.DecodeString(out.Faces[i].Emb64)
		if err != nil || len(raw) != EmbDim*4 {
			return nil, fmt.Errorf("worker emb %d: bad size", i)
		}
		out.Faces[i].Emb = DecodeEmb(raw)
		out.Faces[i].Emb64 = ""
	}
	return &out, nil
}

func DecodeEmb(raw []byte) []float32 {
	v := make([]float32, len(raw)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
	}
	return v
}

func EncodeEmb(v []float32) []byte {
	b := make([]byte, len(v)*4)
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(f))
	}
	return b
}

// FaceIndex keeps every stored embedding in memory for brute-force search.
type FaceIndex struct {
	mu    sync.RWMutex
	photo []string    // photo ID per face
	emb   [][]float32 // L2-normalized
}

// LoadFaceIndex reads all faces of published photos.
func LoadFaceIndex(db *sql.DB) (*FaceIndex, error) {
	ix := &FaceIndex{}
	return ix, ix.Reload(db)
}

// Reload rebuilds the index from the DB (after hide/remove/delete-all).
func (ix *FaceIndex) Reload(db *sql.DB) error {
	rows, err := db.Query(`SELECT f.photo_id, f.emb FROM faces f JOIN photos p ON p.id = f.photo_id WHERE p.status = 'published'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ph []string
	var em [][]float32
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return err
		}
		if len(raw) != EmbDim*4 {
			continue
		}
		ph = append(ph, id)
		em = append(em, DecodeEmb(raw))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	ix.mu.Lock()
	ix.photo, ix.emb = ph, em
	ix.mu.Unlock()
	return nil
}

// Add appends the faces of one newly indexed (published) photo.
func (ix *FaceIndex) Add(photoID string, faces []Face) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	for _, f := range faces {
		ix.photo = append(ix.photo, photoID)
		ix.emb = append(ix.emb, f.Emb)
	}
}

func (ix *FaceIndex) Len() int {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return len(ix.emb)
}

type Match struct {
	PhotoID string
	Score   float64 // best cosine similarity in that photo
}

// Search returns photos with a face at or above threshold, best first, at most limit.
func (ix *FaceIndex) Search(q []float32, threshold float64, limit int) []Match {
	ix.mu.RLock()
	best := map[string]float64{}
	for i, e := range ix.emb {
		var dot float32
		for j := range e {
			dot += e[j] * q[j]
		}
		if s := float64(dot); s >= threshold && s > best[ix.photo[i]] {
			best[ix.photo[i]] = s
		}
	}
	ix.mu.RUnlock()
	out := make([]Match, 0, len(best))
	for id, s := range best {
		out = append(out, Match{id, s})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Score > out[b].Score })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}
