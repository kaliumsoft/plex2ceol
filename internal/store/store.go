// Package store keeps the queue and the play history in SQLite.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"time"

	_ "modernc.org/sqlite"

	"plex2ceol/internal/plex"
)

const version = 1 // PRAGMA user_version of the schema below

const schema = `
CREATE TABLE queue (pos INTEGER PRIMARY KEY, track TEXT NOT NULL, played INTEGER NOT NULL);
CREATE TABLE state (id INTEGER PRIMARY KEY CHECK (id = 1), queue_index INTEGER NOT NULL);
CREATE TABLE history (play_id INTEGER PRIMARY KEY AUTOINCREMENT, played_at INTEGER NOT NULL, track TEXT NOT NULL);
CREATE INDEX history_time ON history (played_at, play_id);
`

type Entry struct {
	Track  plex.Track
	Played bool
}

type Queue struct {
	// Content changes whenever tracks are added or removed, so that Save knows
	// when the rows must be replaced.
	Content int64
	Entries []Entry
	Index   int
}

// Play is one row of the history.
type Play struct {
	plex.Track
	PlayID   string    `json:"playId"`
	PlayedAt time.Time `json:"playedAt"`
}

// record is a queued track with what playback needs and the API must not show.
type record struct {
	plex.Track
	PartKey, Mime, Ext string
	Size               int64
}

// Store is safe for concurrent use, except Save, which has one caller at a time.
type Store struct {
	db *sql.DB
	// What the database holds, known once a Save has succeeded.
	saved   bool
	content int64
	played  []bool
	index   int
}

// Open creates the database if needed and checks that it can be written.
func Open(path string) (*Store, error) {
	db, err := open(path)
	if err != nil {
		return nil, fmt.Errorf("DB_PATH: cannot use the database %q: %w", path, err)
	}
	return &Store{db: db}, nil
}

func open(path string) (_ *sql.DB, err error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// A URI, so that "?" or "#" in the path stay part of it. Temporary files
	// stay in memory: only the database directory has to be writable.
	u := url.URL{Scheme: "file", Path: abs, RawQuery: "_pragma=busy_timeout(5000)&_pragma=temp_store(2)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	defer func() {
		if err != nil {
			db.Close()
		}
	}()

	var found int
	if err := db.QueryRow("PRAGMA user_version").Scan(&found); err != nil {
		return nil, err
	}
	if found > version { // before anything that writes
		return nil, fmt.Errorf("its schema version %d is newer than %d, use a newer plex2ceol or another file", found, version)
	}
	if _, err := db.Exec("PRAGMA journal_mode = WAL"); err != nil {
		return nil, writeError(err)
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, writeError(err)
	}
	defer tx.Rollback()
	create := ""
	if found == 0 {
		create = schema
	}
	// Setting the version writes even when nothing is created, which proves the file is writable.
	if _, err := tx.Exec(create + "PRAGMA user_version = " + strconv.Itoa(version)); err != nil {
		return nil, writeError(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, writeError(err)
	}
	return db, nil
}

func writeError(err error) error {
	return fmt.Errorf("not writable, check the permissions of the file and its directory: %w", err)
}

func (s *Store) Close() error { return s.db.Close() }

// Load returns the saved queue, empty with Index -1 if there is none.
func (s *Store) Load() (Queue, error) {
	q := Queue{Index: -1}
	err := s.db.QueryRow("SELECT queue_index FROM state").Scan(&q.Index)
	if err != nil && err != sql.ErrNoRows {
		return q, err
	}
	rows, err := s.db.Query("SELECT track, played FROM queue ORDER BY pos")
	if err != nil {
		return q, err
	}
	defer rows.Close()
	for rows.Next() {
		var text []byte
		var e Entry
		var r record
		if err := rows.Scan(&text, &e.Played); err != nil {
			return q, err
		}
		if err := json.Unmarshal(text, &r); err != nil {
			return q, fmt.Errorf("damaged queue entry: %w", err)
		}
		e.Track = r.Track
		e.Track.PartKey, e.Track.Mime, e.Track.Ext, e.Track.Size = r.PartKey, r.Mime, r.Ext, r.Size
		q.Entries = append(q.Entries, e)
	}
	return q, rows.Err()
}

// Save writes the queue and adds plays to the history, all or nothing. While the
// content is unchanged only the changed rows are written.
func (s *Store) Save(q Queue, plays []Play) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if !s.saved || q.Content != s.content {
		if _, err := tx.Exec("DELETE FROM queue"); err != nil {
			return err
		}
		insert, err := tx.Prepare("INSERT INTO queue (pos, track, played) VALUES (?, ?, ?)")
		if err != nil {
			return err
		}
		defer insert.Close()
		for i, e := range q.Entries {
			t := e.Track
			text, err := json.Marshal(record{t, t.PartKey, t.Mime, t.Ext, t.Size})
			if err != nil {
				return err
			}
			if _, err := insert.Exec(i, string(text), e.Played); err != nil {
				return err
			}
		}
	} else {
		for i, e := range q.Entries {
			if e.Played != s.played[i] {
				if _, err := tx.Exec("UPDATE queue SET played = ? WHERE pos = ?", e.Played, i); err != nil {
					return err
				}
			}
		}
	}
	if !s.saved || q.Index != s.index {
		if _, err := tx.Exec("INSERT OR REPLACE INTO state (id, queue_index) VALUES (1, ?)", q.Index); err != nil {
			return err
		}
	}
	for _, p := range plays {
		text, err := json.Marshal(p.Track)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO history (played_at, track) VALUES (?, ?)", p.PlayedAt.Unix(), string(text)); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	s.saved, s.content, s.index = true, q.Content, q.Index
	s.played = s.played[:0]
	for _, e := range q.Entries {
		s.played = append(s.played, e.Played)
	}
	return nil
}

// History returns one page, newest first, and the number of plays.
func (s *Store) History(ctx context.Context, offset, limit int) ([]Play, int, error) {
	out := []Play{}
	var total int
	// One transaction, so a play saved meanwhile cannot make total and page disagree.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, 0, err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM history").Scan(&total); err != nil {
		return out, 0, err
	}
	rows, err := tx.QueryContext(ctx,
		"SELECT play_id, played_at, track FROM history ORDER BY played_at DESC, play_id DESC LIMIT ? OFFSET ?", limit, offset)
	if err != nil {
		return out, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var p Play
		var at int64
		var text []byte
		if err := rows.Scan(&p.PlayID, &at, &text); err != nil {
			return out, 0, err
		}
		if err := json.Unmarshal(text, &p.Track); err != nil {
			return out, 0, fmt.Errorf("damaged history entry: %w", err)
		}
		p.PlayedAt = time.Unix(at, 0).UTC()
		out = append(out, p)
	}
	return out, total, rows.Err()
}
