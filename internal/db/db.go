// Package db opens the SQLite database and creates the schema.
package db

import (
	"database/sql"
	"fmt"
	"os"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS authors (
	id   INTEGER PRIMARY KEY,
	name TEXT NOT NULL UNIQUE
);

CREATE TABLE IF NOT EXISTS photos (
	id          TEXT PRIMARY KEY,              -- random, unguessable
	file        TEXT NOT NULL,                 -- path under data/, e.g. photos/<id>.jpg
	orig_name   TEXT NOT NULL DEFAULT '',      -- shown to admin only, never used as a path
	sha256      TEXT NOT NULL UNIQUE,          -- skip duplicate uploads
	taken_at    INTEGER,                       -- unix seconds: exif_time + the camera's time_shifts.seconds; NULL if unknown
	exif_time   INTEGER,                       -- unix seconds as written by the camera (EXIF DateTimeOriginal, Bangkok), never changed
	width       INTEGER NOT NULL,              -- after EXIF orientation
	height      INTEGER NOT NULL,
	bytes       INTEGER NOT NULL,
	exif_artist TEXT NOT NULL DEFAULT '',      -- hint for assigning the author
	camera      TEXT NOT NULL DEFAULT '',      -- EXIF Make + Model, hint for the per-camera time shift
	event       TEXT NOT NULL DEFAULT '',      -- events.All ID, '' = not tagged
	floor       INTEGER NOT NULL DEFAULT 0,    -- 0 = unknown
	author_id   INTEGER REFERENCES authors(id) ON DELETE SET NULL,
	status      TEXT NOT NULL DEFAULT 'published' CHECK (status IN ('published','hidden','removed')),
	faces_done  INTEGER NOT NULL DEFAULT 0,    -- 0 = queued, 1 = done, -1 = failed, 2 = indexing off (admin deleted all face data)
	uploaded_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS photos_taken  ON photos(status, taken_at);
CREATE INDEX IF NOT EXISTS photos_event  ON photos(status, event);
CREATE INDEX IF NOT EXISTS photos_author ON photos(status, author_id);
CREATE INDEX IF NOT EXISTS photos_faces  ON photos(faces_done);

CREATE TABLE IF NOT EXISTS faces (
	id       INTEGER PRIMARY KEY,
	photo_id TEXT NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
	x REAL NOT NULL, y REAL NOT NULL, w REAL NOT NULL, h REAL NOT NULL, -- 0..1 of the oriented image
	score    REAL NOT NULL,
	emb      BLOB NOT NULL                     -- 512 x float32 little-endian, L2-normalized
);
CREATE INDEX IF NOT EXISTS faces_photo ON faces(photo_id);

CREATE TABLE IF NOT EXISTS removal_requests (
	id         INTEGER PRIMARY KEY,
	photo_ids  TEXT NOT NULL,                  -- JSON array of photo IDs
	reason     TEXT NOT NULL DEFAULT '',
	contact    TEXT NOT NULL DEFAULT '',       -- cleared when the request is closed
	status     TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','rejected')),
	created_at INTEGER NOT NULL,
	decided_at INTEGER
);

CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT PRIMARY KEY,               -- sha256 of the cookie token
	expires_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS time_shifts (
	camera  TEXT PRIMARY KEY,                  -- EXIF Make + Model (+ serial if present)
	seconds INTEGER NOT NULL                   -- added to EXIF time to fix a wrong camera clock
);
CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,                    -- e.g. 'admin_hash' (bcrypt; overrides OCP_ADMIN_HASH once set)
	value TEXT NOT NULL
);
-- Changing a shift: UPDATE photos SET taken_at = exif_time + ? WHERE camera = ? AND exif_time IS NOT NULL
`

// Open opens (and creates if needed) the database at path with mode 600.
func Open(path string) (*sql.DB, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create db: %w", err)
	}
	f.Close()
	dsn := "file:" + path + "?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	d, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	d.SetMaxOpenConns(4)
	if _, err := d.Exec(schema); err != nil {
		d.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	return d, nil
}
