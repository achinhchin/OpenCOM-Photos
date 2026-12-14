package app

// Part 9: daily database backup to data/backups/photos-YYYYMMDD.db (keeps 14).
// Photos themselves are not copied: they are re-importable from the source.

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/achinhchin/OpenCOM-Photos/internal/events"
)

const keepBackups = 14

func init() { startHooks = append(startHooks, (*Server).backupLoop) }

func (s *Server) backupLoop(ctx context.Context) {
	for {
		if err := s.Backup(ctx); err != nil {
			log.Printf("backup: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(6 * time.Hour): // a new file only once per day
		}
	}
}

// Backup writes today's copy if it doesn't exist yet and prunes old ones.
func (s *Server) Backup(ctx context.Context) error {
	dir := filepath.Join(s.Cfg.DataDir, "backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, "photos-"+time.Now().In(events.Bangkok).Format("20060102")+".db")
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	if _, err := s.DB.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	old, _ := filepath.Glob(filepath.Join(dir, "photos-*.db"))
	sort.Strings(old)
	for len(old) > keepBackups {
		os.Remove(old[0])
		old = old[1:]
	}
	return nil
}
