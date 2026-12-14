// Command import adds JPEG photos from folders or files to the gallery.
//
//	go run ./cmd/import [-data ./data] <folder|files...>
//
// Folders are walked recursively for *.jpg / *.jpeg (any case). Duplicates
// (same bytes) are skipped. Face indexing is done later by the running
// server's background queue, so the face worker is not needed here.
package main

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/achinhchin/OpenCOM-Photos/internal/app"
	"github.com/achinhchin/OpenCOM-Photos/internal/db"
)

func main() {
	def := os.Getenv("OCP_DATA")
	if def == "" {
		def = "./data"
	}
	dataDir := flag.String("data", def, "data directory (holds photos.db, photos/, thumbs/)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: import [-data ./data] <folder|files...>\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	for _, d := range []string{"", "photos", "thumbs"} {
		if err := os.MkdirAll(filepath.Join(*dataDir, d), 0o700); err != nil {
			fatal(err)
		}
	}
	d, err := db.Open(filepath.Join(*dataDir, "photos.db"))
	if err != nil {
		fatal(err)
	}
	defer d.Close()
	s := &app.Server{Cfg: app.Config{DataDir: *dataDir}, DB: d}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	var nNew, nDup, nErr int
	one := func(path string) {
		id, dup, err := ingestFile(ctx, s, path)
		switch {
		case err != nil:
			nErr++
			fmt.Fprintf(os.Stderr, "error %s: %v\n", path, err)
		case dup:
			nDup++
			fmt.Printf("dup   %s (%s)\n", path, id)
		default:
			nNew++
			fmt.Printf("new   %s (%s)\n", path, id)
		}
	}
	for _, arg := range flag.Args() {
		st, err := os.Stat(arg)
		if err != nil {
			nErr++
			fmt.Fprintf(os.Stderr, "error %s: %v\n", arg, err)
			continue
		}
		if !st.IsDir() {
			one(arg)
			continue
		}
		err = filepath.WalkDir(arg, func(p string, de fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				nErr++
				fmt.Fprintf(os.Stderr, "error %s: %v\n", p, err)
				return nil
			}
			if de.Type().IsRegular() && isJPEGName(p) {
				one(p)
			}
			return nil
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "stopped: %v\n", err)
			break
		}
	}
	fmt.Printf("new %d, dup %d, error %d\n", nNew, nDup, nErr)
	if nErr > 0 {
		os.Exit(1)
	}
}

func isJPEGName(p string) bool {
	ext := strings.ToLower(filepath.Ext(p))
	return ext == ".jpg" || ext == ".jpeg"
}

func ingestFile(ctx context.Context, s *app.Server, path string) (string, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	return s.Ingest(ctx, f, filepath.Base(path))
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "import:", err)
	os.Exit(1)
}
