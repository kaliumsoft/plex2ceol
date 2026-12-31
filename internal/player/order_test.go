package player

import (
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"plex2ceol/internal/plex"
	"plex2ceol/internal/renderer/renderertest"
)

func many(ids string) (out []plex.Track) {
	for _, id := range ids {
		out = append(out, track(string(id)))
	}
	return out
}

func order(p *Player) (ids string) {
	for _, it := range p.State().Queue {
		ids += it.ID
	}
	return ids
}

// entries is what must stay together when the order changes.
func entries(p *Player) map[string]Item {
	out := map[string]Item{}
	for _, it := range p.State().Queue {
		out[it.EntryID] = it
	}
	return out
}

func status(err error) int {
	var pe *Error
	if errors.As(err, &pe) {
		return pe.Status
	}
	return 0
}

// idle is a player that never runs, so it has no CEOL to reach.
func idle(ids string, index int) *Player {
	p := New(Options{Intervals: fast})
	p.Append(many(ids))
	p.index = index
	return p
}

func TestMove(t *testing.T) {
	for _, c := range []struct {
		index     int
		id, to    string
		want      string
		wantIndex int
	}{
		// Before the current entry c.
		{2, "a", "up", "abcde", 2},
		{2, "b", "up", "bacde", 2},
		{2, "a", "down", "bacde", 2},
		{2, "b", "down", "acbde", 1},
		{2, "a", "top", "bcade", 1},
		{2, "b", "top", "acbde", 1},
		{2, "a", "bottom", "bcdea", 1},
		// The current entry.
		{2, "c", "up", "acbde", 1},
		{2, "c", "down", "abdce", 3},
		{2, "c", "top", "cabde", 0},
		{2, "c", "bottom", "abdec", 4},
		// After it.
		{2, "d", "up", "abdce", 3},
		{2, "d", "down", "abced", 2},
		{2, "d", "top", "abcde", 2},
		{2, "e", "top", "abced", 2},
		{2, "e", "down", "abcde", 2},
		{2, "e", "bottom", "abcde", 2},
		{2, "d", "bottom", "abced", 2},
		// The current entry at an end.
		{0, "a", "up", "abcde", 0},
		{0, "a", "top", "abcde", 0},
		{4, "e", "down", "abcde", 4},
		{4, "a", "top", "bcdea", 3},
		// No current entry.
		{-1, "c", "top", "cabde", -1},
		{-1, "a", "top", "abcde", -1},
		{-1, "c", "up", "acbde", -1},
		{-1, "c", "down", "abdce", -1},
		{-1, "c", "bottom", "abdec", -1},
	} {
		p := idle("abcde", c.index)
		before, rev := entries(p), p.State().QueueRev
		id := p.queue[strings.Index("abcde", c.id)].EntryID
		if err := p.Move(id, c.to); err != nil {
			t.Fatal(c, err)
		}
		s := p.State()
		if order(p) != c.want || s.Index != c.wantIndex {
			t.Errorf("%+v: %s, index %d", c, order(p), s.Index)
		}
		if changed := c.want != "abcde"; (s.QueueRev != rev) != changed {
			t.Errorf("%+v: queueRev changed %v", c, !changed)
		}
		for id, it := range entries(p) {
			if it != before[id] {
				t.Errorf("%+v: entry %s changed", c, id)
			}
		}
	}

	p := idle("ab", 0)
	if got := status(p.Move("99", "up")); got != http.StatusNotFound {
		t.Fatal("unknown entry", got)
	}
	if got := status(p.Move(p.queue[0].EntryID, "sideways")); got != http.StatusBadRequest {
		t.Fatal("unknown to", got)
	}
}

func TestShuffle(t *testing.T) {
	const ids = "abcdefghijklmnopqrst"
	for _, index := range []int{-1, 0, 3, 17} {
		p := idle(ids, index)
		p.queue[1].Played = true
		before, rev := entries(p), p.State().QueueRev
		if err := p.Shuffle(); err != nil {
			t.Fatal(err)
		}
		got, kept := order(p), index+1
		sorted := []byte(got)
		slices.Sort(sorted)
		// 17 leaves two entries, which a shuffle may well keep in order.
		if got[:kept] != ids[:kept] || string(sorted) != ids || index < 17 && got == ids {
			t.Fatalf("index %d: %s", index, got)
		}
		if p.State().Index != index || p.State().QueueRev == rev {
			t.Fatalf("index %d, queueRev %d", p.State().Index, p.State().QueueRev)
		}
		for id, it := range entries(p) {
			if it != before[id] {
				t.Fatalf("entry %s changed", id)
			}
		}
	}

	for _, c := range []struct {
		ids   string
		index int
	}{{"", -1}, {"a", -1}, {"a", 0}, {"ab", 0}, {"abc", 2}} {
		p := idle(c.ids, c.index)
		rev := p.State().QueueRev
		if err := p.Shuffle(); status(err) != http.StatusConflict || err.Error() == "" || p.State().QueueRev != rev {
			t.Fatalf("%+v: %v", c, err)
		}
	}
}

// Playing, paused and stopped: the device is told nothing and the order is saved.
func TestReorderSendsNothingAndIsSaved(t *testing.T) {
	db := openStore(t, filepath.Join(t.TempDir(), "q.db"))
	p, fake := setupWith(t, fast, db)
	const ids = "123456789"
	if err := p.Play(many(ids), 2); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "playing", func() bool { return p.State().State == playing })

	for _, state := range []string{playing, paused, stopped} {
		if state != playing {
			if err := p.Control(map[string]string{paused: "pause", stopped: "stop"}[state]); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{paused: "Pause", stopped: "Stop"}[state]
			waitFor(t, want, func() bool { return fake.Count(want) == 1 })
		}
		settle(t, fake)
		calls, uri, current := fake.Get().Calls, fake.Get().URI, p.State().Queue[p.State().Index]
		if err := p.Shuffle(); err != nil {
			t.Fatal(err)
		}
		if err := p.Move(current.EntryID, "down"); err != nil {
			t.Fatal(err)
		}
		if err := p.Move(current.EntryID, "up"); err != nil {
			t.Fatal(err)
		}
		if err := p.Move(p.State().Queue[0].EntryID, "top"); err != nil {
			t.Fatal(err)
		}
		settle(t, fake)
		s := p.State()
		if s.State != state || s.Queue[s.Index] != current || !slices.Equal(fake.Get().Calls, calls) || fake.Get().URI != uri {
			t.Fatalf("%s: now %s, calls %v", state, s.State, fake.Get().Calls)
		}
		want := order(p)
		waitFor(t, "the saved order", func() bool {
			got, _, index := saved(t, db)
			return got == want && index == s.Index
		})
		if _, played, index := saved(t, db); !slices.Equal(played, marks(p)) || !played[index] {
			t.Fatalf("saved marks %v", played)
		}
	}
}

// The track ends while the queue is reordered: the new order decides what is next.
func TestReorderAtTrackEnd(t *testing.T) {
	for name, reorder := range map[string]func(*Player) error{
		"shuffle": (*Player).Shuffle,
		"move":    func(p *Player) error { return p.Move(p.State().Queue[8].EntryID, "top") },
	} {
		t.Run(name, func(t *testing.T) {
			p, fake := setup(t, fast)
			var tracks []plex.Track
			for i := range 9 {
				tracks = append(tracks, track(strconv.Itoa(i)))
			}
			if err := p.Play(tracks, 0); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "playing", func() bool { return p.State().State == playing })
			fake.Set(func(s *renderertest.State) { s.Position = "0:03:15" })
			waitFor(t, "position", func() bool { return p.State().Position == 195 })

			held, release := make(chan struct{}), make(chan struct{})
			var once atomic.Bool
			fake.Set(func(s *renderertest.State) {
				s.Hold = func(a string) {
					if a == "GetTransportInfo" && once.CompareAndSwap(false, true) {
						held <- struct{}{}
						<-release
					}
				}
			})
			<-held
			deviceStops(fake)
			if err := reorder(p); err != nil {
				t.Fatal(err)
			}
			next := p.State().Queue[1]
			close(release)
			waitFor(t, "the next track", func() bool {
				s := p.State()
				return s.Index == 0 && s.State == playing && s.Queue[0].EntryID == next.EntryID
			})
			if uri := fake.Get().URI; !strings.Contains(uri, next.token) || fake.Count("SetAVTransportURI") != 2 {
				t.Fatalf("played %s, calls %v", uri, fake.Get().Calls)
			}
		})
	}
}

func TestFinishedEntryLeavesQueue(t *testing.T) {
	p := idle("aa", 0)
	for _, want := range []string{"a", ""} {
		p.state, p.position, p.duration = playing, 200, 200
		p.playedAt = time.Now()
		rev := p.State().QueueRev
		p.apply("STOPPED", "", 200, 200)
		if order(p) != want || p.State().QueueRev == rev {
			t.Fatalf("remaining queue %q, want %q", order(p), want)
		}
	}
	if p.state != stopped || p.index != -1 {
		t.Fatal(p.State())
	}
}

func TestRepeatQueue(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		p := idle("ab", 1)
		p.SetRepeat(enabled)
		p.state, p.position, p.duration = playing, 200, 200
		p.playedAt = time.Now()
		p.apply("STOPPED", "", 200, 200)
		if enabled && (p.index != 0 || p.state != loading || order(p) != "ab") {
			t.Fatal("queue did not repeat")
		}
		if !enabled && (p.state != stopped || p.index != -1 || order(p) != "a") {
			t.Fatal("queue did not stop")
		}
		if p.State().Repeat != enabled {
			t.Fatal("repeat missing from state")
		}
	}
}

func TestMoveBefore(t *testing.T) {
	p := idle("abcd", 2)
	if err := p.Move(p.queue[0].EntryID, "before:"+p.queue[3].EntryID); err != nil {
		t.Fatal(err)
	}
	if order(p) != "bcad" || p.State().Index != 1 {
		t.Fatal(order(p), p.State().Index)
	}
	if err := p.Move(p.queue[3].EntryID, "before:"+p.queue[0].EntryID); err != nil {
		t.Fatal(err)
	}
	if order(p) != "dbca" || p.State().Index != 2 {
		t.Fatal(order(p), p.State().Index)
	}
}
