package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/achinhchin/OpenCOM-Photos/internal/db"
)

func TestBackup(t *testing.T) {
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "photos.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := &Server{Cfg: Config{DataDir: dir}, DB: d}
	for i := 0; i < 20; i++ { // fake old backups to prune
		os.MkdirAll(filepath.Join(dir, "backups"), 0o700)
		os.WriteFile(filepath.Join(dir, "backups", "photos-2026010"+string(rune('a'+i))+".db"), nil, 0o600)
	}
	if err := s.Backup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.Backup(context.Background()); err != nil { // second call: no-op
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "backups", "photos-*.db"))
	if len(files) != keepBackups {
		t.Fatalf("want %d backups, got %d", keepBackups, len(files))
	}
	newest := files[len(files)-1]
	st, err := os.Stat(newest)
	if err != nil || st.Size() == 0 || st.Mode().Perm() != 0o600 {
		t.Fatalf("bad newest backup %s: %v %v", newest, st, err)
	}
}
