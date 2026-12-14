// Package app is the HTTP application. Each part owns its own file:
//
//	app.go          shared: Server, config, middleware, helpers (Part 1)
//	ingest.go       Part 2: storing uploads, EXIF, thumbnails, face queue
//	gallery.go      Part 4: public pages, API, files, downloads
//	facesearch.go   Part 5: selfie search
//	removal.go      Part 6: "remove photos of me" requests
//	admin.go        Part 7: login, upload UI, tagging, approvals
//
// Each part registers its routes in its own routesX function, called from Routes.
package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/hex"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Config struct {
	Addr           string  // OCP_ADDR, default 127.0.0.1:2020
	DataDir        string  // OCP_DATA, default ./data
	FaceSock       string  // OCP_FACE_SOCK, default <data>/face.sock
	AdminUser      string  // OCP_ADMIN_USER
	AdminHash      string  // OCP_ADMIN_HASH (bcrypt)
	MatchThreshold float64 // OCP_MATCH_THRESHOLD, cosine similarity
}

func LoadConfig() Config {
	c := Config{
		Addr:           env("OCP_ADDR", "127.0.0.1:2020"),
		DataDir:        env("OCP_DATA", "./data"),
		AdminUser:      env("OCP_ADMIN_USER", "admin"),
		AdminHash:      os.Getenv("OCP_ADMIN_HASH"),
		MatchThreshold: 0.45,
	}
	c.FaceSock = env("OCP_FACE_SOCK", c.DataDir+"/face.sock")
	if v, err := strconv.ParseFloat(os.Getenv("OCP_MATCH_THRESHOLD"), 64); err == nil && v > 0 && v < 1 {
		c.MatchThreshold = v
	}
	return c
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

type Server struct {
	Cfg    Config
	DB     *sql.DB
	Tmpl   *template.Template
	Static fs.FS
	Face   *FaceClient // talks to the Python worker (Part 3 contract, docs/WORKER_PROTOCOL.md)

	// Faces is the in-memory embedding index used by face search (Part 5).
	Faces *FaceIndex
}

// Routes builds the whole handler: every part's routes + shared middleware.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", staticHandler(s.Static)))
	s.routesGallery(mux)
	s.routesFaceSearch(mux)
	s.routesRemoval(mux)
	s.routesAdmin(mux)
	return securityHeaders(mux)
}

func staticHandler(f fs.FS) http.Handler {
	h := http.FileServerFS(f)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") { // no directory listings
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=86400")
		h.ServeHTTP(w, r)
	})
}

// securityHeaders sets the headers from Plan.md Part 8/9 on every response.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob: data:; style-src 'self'; script-src 'self'; font-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Permissions-Policy", "camera=(self), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

// ClientIP returns the visitor's IP. The app only listens on localhost behind
// cloudflared, so CF-Connecting-IP is trusted when the peer is loopback.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if cf := r.Header.Get("CF-Connecting-IP"); cf != "" && net.ParseIP(cf) != nil {
			return cf
		}
	}
	return host
}

// SameOrigin reports whether a state-changing request comes from this site.
func SameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return false
	}
	return o == "https://"+r.Host || o == "http://"+r.Host
}

// NewID returns a random, URL-safe, unguessable ID (80 bits).
func NewID() string {
	b := make([]byte, 10)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
}

// Render executes a template; on error it logs and sends a generic 500.
func (s *Server) Render(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.Tmpl.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("render %s: %v", name, err)
	}
}

// Fail logs the real error and sends a generic message to the browser.
func Fail(w http.ResponseWriter, code int, err error) {
	if err != nil {
		log.Printf("error %d: %v", code, err)
	}
	http.Error(w, http.StatusText(code), code)
}

// RateLimiter is a fixed-window limiter keyed by string (usually ClientIP).
type RateLimiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string]*window
}

type window struct {
	start time.Time
	n     int
}

func NewRateLimiter(max int, per time.Duration) *RateLimiter {
	return &RateLimiter{max: max, window: per, hits: map[string]*window{}}
}

// Allow records a hit for key and reports whether it is within the limit.
func (l *RateLimiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.hits) > 10000 { // drop old windows so memory stays bounded
		for k, v := range l.hits {
			if now.Sub(v.start) > l.window {
				delete(l.hits, k)
			}
		}
	}
	w := l.hits[key]
	if w == nil || now.Sub(w.start) > l.window {
		l.hits[key] = &window{start: now, n: 1}
		return true
	}
	w.n++
	return w.n <= l.max
}

// AssetVersion is a short hash of every static file, appended to asset URLs
// (?v=) so a new build is never served from an old browser or Cloudflare cache.
var AssetVersion = "dev"

// SetAssetVersion hashes the static files once at startup.
func SetAssetVersion(static fs.FS) {
	h := sha256.New()
	fs.WalkDir(static, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(static, p)
		if err != nil {
			return err
		}
		h.Write([]byte(p))
		h.Write(b)
		return nil
	})
	AssetVersion = hex.EncodeToString(h.Sum(nil))[:10]
}

// TemplateFuncs are available in every template. Parts may add entries in
// their own file's init() (e.g. TemplateFuncs["x"] = ...).
var TemplateFuncs = template.FuncMap{"assetv": func() string { return AssetVersion }}

// Start launches background jobs. Parts add jobs via the startHooks list in
// their own file's init().
func (s *Server) Start(ctx context.Context) {
	for _, h := range startHooks {
		go h(s, ctx)
	}
}

var startHooks []func(*Server, context.Context)
