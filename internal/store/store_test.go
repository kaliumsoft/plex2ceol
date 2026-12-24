package store

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"plex2ceol/internal/plex"
)

func mustOpen(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func track(id string) plex.Track {
	return plex.Track{ID: id, Title: `T "` + id + `"`, Artist: "A", Album: "B", AlbumID: "9", Disc: 1, Number: 2,
		Duration: 200, Format: "FLAC 24/96", Transcoded: true, PartKey: "/library/parts/" + id, Size: 123, Mime: "audio/mpeg", Ext: "mp3"}
}

func TestQueueSurvivesReopen(t *testing.T) {
	// The characters mean something in a URI.
	path := filepath.Join(t.TempDir(), "a b?c#d%20.db")
	s := mustOpen(t, path)
	if q, err := s.Load(); err != nil || q.Index != -1 || len(q.Entries) != 0 {
		t.Fatalf("new database: %+v %v", q, err)
	}
	want := Queue{Entries: []Entry{{track("1"), true}, {track("2"), false}, {track("1"), false}}, Index: 1}
	if err := s.Save(want, nil); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("database is not at DB_PATH: %v", err)
	}
	if got, err := mustOpen(t, path).Load(); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestOnlyChangedRowsAreWritten(t *testing.T) {
	s := mustOpen(t, filepath.Join(t.TempDir(), "q.db"))
	q := Queue{Content: 1, Index: 0}
	for range 500 {
		q.Entries = append(q.Entries, Entry{Track: track("1")})
	}
	save := func() (rows int) {
		t.Helper()
		changes := func() (n int) {
			if err := s.db.QueryRow("SELECT total_changes()").Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		before := changes()
		if err := s.Save(q, nil); err != nil {
			t.Fatal(err)
		}
		return changes() - before
	}
	if n := save(); n != 501 {
		t.Fatalf("first save wrote %d rows", n)
	}
	q.Index = 1
	if n := save(); n != 1 {
		t.Fatalf("index change wrote %d rows", n)
	}
	q.Entries[7].Played = true
	if n := save(); n != 1 {
		t.Fatalf("played mark wrote %d rows", n)
	}
	q.Content, q.Entries = 2, q.Entries[:3]
	save()
	if got, err := s.Load(); err != nil || len(got.Entries) != 3 || got.Index != 1 {
		t.Fatalf("after shrinking: %d entries, index %d, %v", len(got.Entries), got.Index, err)
	}
}

func TestHistoryOrderAndPaging(t *testing.T) {
	s := mustOpen(t, filepath.Join(t.TempDir(), "h.db"))
	at := func(sec int64) time.Time { return time.Unix(sec, 0).UTC() }
	for _, p := range []Play{{Track: track("1"), PlayedAt: at(100)}, {Track: track("2"), PlayedAt: at(300)},
		{Track: track("3"), PlayedAt: at(200)}, {Track: track("4"), PlayedAt: at(200)}} {
		if err := s.Save(Queue{Index: -1}, []Play{p}); err != nil {
			t.Fatal(err)
		}
	}
	var ids []string
	for offset := 0; offset < 6; offset += 2 {
		page, total, err := s.History(context.Background(), offset, 2)
		if err != nil || total != 4 || page == nil {
			t.Fatalf("total %d, %v", total, err)
		}
		for _, p := range page {
			ids = append(ids, p.ID)
		}
	}
	if got := strings.Join(ids, ""); got != "2431" {
		t.Fatalf("order %s", got)
	}
	page, _, _ := s.History(context.Background(), 0, 1)
	want := track("2")
	want.PartKey, want.Size, want.Mime, want.Ext = "", 0, "", ""
	if page[0].Track != want || !page[0].PlayedAt.Equal(at(300)) || page[0].PlayID == "" {
		t.Fatalf("got %+v", page[0])
	}
}

func TestUnusableDatabase(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("not a database, just some text that is long enough to be read as a header ......................................"), 0o600); err != nil {
		t.Fatal(err)
	}
	newer := filepath.Join(dir, "newer.db")
	s := mustOpen(t, newer)
	if _, err := s.db.Exec("PRAGMA journal_mode = DELETE; PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	before, _ := os.ReadFile(newer)

	paths := map[string]string{
		filepath.Join(dir, "missing", "a.db"): "",
		filepath.Join(file, "a.db"):           "",
		file:                                  "",
		newer:                                 "newer",
	}
	if os.Geteuid() != 0 { // root ignores the permissions
		readOnly := filepath.Join(dir, "readonly.db")
		mustOpen(t, readOnly).Close()
		closed := filepath.Join(dir, "closed")
		if err := os.Chmod(readOnly, 0o400); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(closed, 0o500); err != nil {
			t.Fatal(err)
		}
		paths[readOnly], paths[filepath.Join(closed, "a.db")] = "writable", ""
	}
	for path, want := range paths {
		s, err := Open(path)
		if err == nil {
			s.Close()
			t.Errorf("opened %s", path)
		} else if !strings.Contains(err.Error(), "DB_PATH") || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", path, err)
		}
	}
	if after, _ := os.ReadFile(newer); string(after) != string(before) {
		t.Error("a newer database was altered")
	}
}
