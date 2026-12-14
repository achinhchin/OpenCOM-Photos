// opencom-photos serves the OpenCom CU 2026 photo site. See README.md.
package main

import (
	"context"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/achinhchin/OpenCOM-Photos/internal/app"
	"github.com/achinhchin/OpenCOM-Photos/internal/db"
	"github.com/achinhchin/OpenCOM-Photos/web"
)

func main() {
	if len(os.Args) > 1 { // no flags: configuration comes from the environment (.env via run-server.sh)
		fmt.Fprintln(os.Stderr, "usage: opencom-photos (no arguments; set OCP_* environment variables, see .env.example)")
		os.Exit(2)
	}
	cfg := app.LoadConfig()
	for _, d := range []string{"", "photos", "thumbs"} {
		if err := os.MkdirAll(filepath.Join(cfg.DataDir, d), 0o700); err != nil {
			log.Fatal(err)
		}
	}
	d, err := db.Open(filepath.Join(cfg.DataDir, "photos.db"))
	if err != nil {
		log.Fatal(err)
	}
	defer d.Close()

	app.SetAssetVersion(web.Static)
	tmpl, err := template.New("").Funcs(app.TemplateFuncs).ParseFS(web.Templates, "*.html", "*/*.html")
	if err != nil {
		log.Fatal(err)
	}
	faces, err := app.LoadFaceIndex(d)
	if err != nil {
		log.Fatal(err)
	}
	s := &app.Server{Cfg: cfg, DB: d, Tmpl: tmpl, Static: web.Static, Face: app.NewFaceClient(cfg.FaceSock), Faces: faces}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s.Start(ctx) // background jobs (face indexing queue, cleanup)

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           s.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		<-ctx.Done()
		sh, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(sh)
	}()
	log.Printf("opencom-photos on http://%s (%d faces indexed)", cfg.Addr, faces.Len())
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
