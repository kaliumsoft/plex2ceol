package player

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"testing"

	"plex2ceol/internal/plex"
	"plex2ceol/internal/renderer/renderertest"
	"plex2ceol/internal/store"
)

func openStore(t *testing.T, path string) *store.Store {
	t.Helper()
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// saved returns the track ids and played marks on disk.
func saved(t *testing.T, db *store.Store) (ids string, played []bool, index int) {
	t.Helper()
	q, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range q.Entries {
		ids += e.Track.ID
		played = append(played, e.Played)
	}
	return ids, played, q.Index
}

func history(t *testing.T, p *Player) (ids string) {
	t.Helper()
	plays, total, err := p.History(context.Background(), 0, 100)
	if err != nil || total != len(plays) {
		t.Fatal(total, err)
	}
	for _, play := range plays {
		ids += play.ID
	}
	return ids
}

func marks(p *Player) (out []bool) {
	for _, it := range p.State().Queue {
		out = append(out, it.Played)
	}
	return out
}

func TestHistoryRecordsOncePerStart(t *testing.T) {
	db := openStore(t, filepath.Join(t.TempDir(), "q.db"))
	p, fake := setupWith(t, fast, db)

	held, release := make(chan struct{}), make(chan struct{})
	fake.Set(func(s *renderertest.State) {
		s.Hold = func(a string) {
			if a == "Play" {
				held <- struct{}{}
				<-release
			}
		}
	})
	if err := p.Play(three(), 0); err != nil {
		t.Fatal(err)
	}
	<-held
	loadingRev := p.State().QueueRev
	if !slices.Equal(marks(p), []bool{false, false, false}) || history(t, p) != "" {
		t.Fatal("recorded before the track started")
	}
	fake.Set(func(s *renderertest.State) { s.Hold = nil })
	close(release)
	waitFor(t, "the first play", func() bool { return history(t, p) == "1" })
	if p.State().QueueRev == loadingRev || !slices.Equal(marks(p), []bool{true, false, false}) {
		t.Fatalf("marks %v, revision unchanged %v", marks(p), p.State().QueueRev == loadingRev)
	}

	rev := p.State().QueueRev
	p.Control("pause")
	waitFor(t, "pause", func() bool { return fake.Count("Pause") == 1 })
	settle(t, fake)
	p.Control("play")
	settle(t, fake)
	if err := p.Seek(60); err != nil {
		t.Fatal(err)
	}
	settle(t, fake)
	fake.Set(func(s *renderertest.State) { s.Position = "0:00:30" })
	waitFor(t, "position", func() bool { return p.State().Position == 30 })
	p.Control("previous") // restarts by seeking
	settle(t, fake)
	if got := history(t, p); got != "1" || p.State().QueueRev != rev {
		t.Fatalf("history %q after pause, resume and seek", got)
	}

	p.Control("next")
	waitFor(t, "the second play", func() bool { return history(t, p) == "21" })
	p.Jump(p.State().Queue[0].EntryID)
	waitFor(t, "a replay", func() bool { return history(t, p) == "121" })
	waitFor(t, "marks on disk", func() bool {
		ids, played, index := saved(t, db)
		return ids == "123" && slices.Equal(played, []bool{true, true, false}) && index == 0
	})

	fake.Set(func(s *renderertest.State) { s.FailSetURI = true })
	p.Play([]plex.Track{track("4"), track("5")}, 0)
	waitFor(t, "failures", func() bool { s := p.State(); return s.State == stopped && s.Error != "" })
	p.Flush()
	if got := history(t, p); got != "121" || !slices.Equal(marks(p), []bool{false, false}) {
		t.Fatalf("a failed track was recorded: %q %v", got, marks(p))
	}
}

func TestRestoreSendsNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.db")
	db := openStore(t, path)
	fake := renderertest.New(t)
	p, stopRun := run(t, fast, db, fake)
	playAt(t, p, fake, "0:00:30", 30)
	p.Control("next")
	waitFor(t, "second track", func() bool { return history(t, p) == "21" })
	oldTokens := []string{p.queue[0].token, p.queue[1].token, p.queue[2].token}
	rev := p.State().QueueRev
	stopRun()
	p.Flush()
	db.Close()

	// The device is still playing the old stream when the app comes back.
	calls := len(fake.Get().Calls)
	db = openStore(t, path)
	p, stopRun = run(t, fast, db, fake)
	defer stopRun()
	settle(t, fake)
	s := p.State()
	if s.State != stopped || s.Index != 1 || len(s.Queue) != 3 || s.Position != 0 || s.Duration != 200 ||
		!slices.Equal(marks(p), []bool{true, true, false}) || s.QueueRev == rev {
		t.Fatalf("restored %+v", s)
	}
	if len(fake.Get().Calls) != calls {
		t.Fatalf("restore sent %v", fake.Get().Calls[calls:])
	}
	for i, old := range oldTokens {
		if _, ok := p.Lookup(old); ok {
			t.Fatal("an old token still works")
		}
		if got, ok := p.Lookup(p.queue[i].token); !ok || got != three()[i] {
			t.Fatalf("entry %d restored as %+v", i, got)
		}
	}
	p.Control("play")
	waitFor(t, "playing again", func() bool { return p.State().State == playing })
	if want := "http://app:6060/stream/" + p.queue[1].token + ".flac"; fake.Get().URI != want {
		t.Fatalf("URI %s", fake.Get().URI)
	}
	waitFor(t, "history", func() bool { return history(t, p) == "221" })
}

func TestSavingCoalescesAndFlushes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.db")
	db := openStore(t, path)
	p := New(Options{Store: db}) // not running: nothing saves on its own
	p.Append(three())
	p.Clear()
	p.Append(three())
	p.Append([]plex.Track{track("4")})
	p.Remove(p.State().Queue[1].EntryID)
	if ids, _, _ := saved(t, db); ids != "" {
		t.Fatalf("commands wrote %q themselves", ids)
	}
	p.Flush()
	if ids, _, _ := saved(t, db); ids != "134" {
		t.Fatalf("saved %q", ids)
	}

	// Shutdown: Run ends, a request still being served adds a track, then Flush.
	db = openStore(t, path)
	p, stopRun := run(t, fast, db, renderertest.New(t))
	for range 50 {
		p.Append([]plex.Track{track("5")})
	}
	stopRun()
	p.Append([]plex.Track{track("6")})
	p.Flush()
	db.Close()
	ids, _, index := saved(t, openStore(t, path))
	if len(ids) != 54 || ids[53] != '6' || index != -1 {
		t.Fatalf("saved %q, index %d", ids, index)
	}
}

func TestFailedWriteIsRetried(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.db")
	db := openStore(t, path)
	other, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	exec := func(statement string) {
		t.Helper()
		if _, err := other.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TRIGGER broken BEFORE INSERT ON queue BEGIN SELECT RAISE(ABORT, 'disk full'); END")

	p, fake := setupWith(t, fast, db)
	playAt(t, p, fake, "0:00:30", 30) // the music plays regardless
	p.Flush()
	if ids, _, _ := saved(t, db); ids != "" || history(t, p) != "" || p.State().Error != "" {
		t.Fatalf("saved %q, history %q", ids, history(t, p))
	}
	exec("DROP TRIGGER broken")
	p.Control("next")
	waitFor(t, "the retry", func() bool {
		ids, _, index := saved(t, db)
		return ids == "123" && index == 1 && history(t, p) == "21"
	})
}
