package player

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"plex2ceol/internal/plex"
	"plex2ceol/internal/renderer"
	"plex2ceol/internal/renderer/renderertest"
	"plex2ceol/internal/store"
)

// Long timeouts by default, so a slow machine cannot trigger them.
var fast = Intervals{
	Active: 2 * time.Millisecond, Idle: 2 * time.Millisecond, Retry: 2 * time.Millisecond,
	Grace: 20 * time.Millisecond, Start: time.Minute, Stale: time.Minute,
}

func track(id string) plex.Track {
	return plex.Track{ID: id, Title: "Track " + id, AlbumID: "9", Duration: 200, Mime: "audio/flac", Ext: "flac", PartKey: "/p/" + id}
}

func three() []plex.Track { return []plex.Track{track("1"), track("2"), track("3")} }

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for " + what)
		}
	}
}

// settle waits for some more polls, so that a wrong reaction would have happened.
func settle(t *testing.T, fake *renderertest.Fake) {
	t.Helper()
	n := fake.Get().Polls
	waitFor(t, "more polls", func() bool { return fake.Get().Polls > n+5 })
}

func setup(t *testing.T, iv Intervals) (*Player, *renderertest.Fake) {
	return setupWith(t, iv, nil)
}

func setupWith(t *testing.T, iv Intervals, db *store.Store) (*Player, *renderertest.Fake) {
	fake := renderertest.New(t)
	p, stop := run(t, iv, db, fake)
	t.Cleanup(stop)
	return p, fake
}

// run starts a player on the fake device; stop ends Run and waits for it.
func run(t *testing.T, iv Intervals, db *store.Store, fake *renderertest.Fake, change ...func(*Options)) (p *Player, stop func()) {
	t.Helper()
	opt := Options{
		Find: func(ctx context.Context) (*renderer.Device, error) {
			d, err := renderer.Connect(ctx, fake.Host())
			if err == nil {
				d.Control = fake.Control.Addr().String()
			}
			return d, err
		},
		PublicURL: "http://app:6060", Listen: ":6060", Intervals: iv, Store: db,
	}
	for _, c := range change {
		c(&opt)
	}
	p = New(opt)
	if db != nil {
		if err := p.Restore(); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	waitFor(t, "the renderer", func() bool { return p.State().Renderer.Online })
	return p, func() { cancel(); <-done }
}

// playAt starts three tracks and lets the device reach the given position.
func playAt(t *testing.T, p *Player, fake *renderertest.Fake, position string, seconds int) {
	t.Helper()
	if err := p.Play(three(), 0); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "playing", func() bool { return p.State().State == playing })
	fake.Set(func(s *renderertest.State) { s.Position = position })
	waitFor(t, "position", func() bool { return p.State().Position == seconds })
}

func deviceStops(fake *renderertest.Fake) {
	fake.Set(func(s *renderertest.State) { s.Transport, s.Position = "STOPPED", "0:00:00" })
}

func TestPlayAndAutoAdvance(t *testing.T) {
	p, fake := setup(t, fast)
	playAt(t, p, fake, "0:03:15", 195)
	first := fake.Get().URI
	item := p.State().Queue[0]
	if first != "http://app:6060/stream/"+item.token+".flac" || !strings.Contains(fake.Get().Metadata, "http://app:6060/art/9") {
		t.Fatalf("URI %s, metadata %s", first, fake.Get().Metadata)
	}
	deviceStops(fake)
	waitFor(t, "second track", func() bool {
		s := p.State()
		return s.Index == 0 && len(s.Queue) == 2 && s.Queue[0].ID == "2" && s.State == playing
	})
	if fake.Get().URI == first || fake.Count("SetAVTransportURI") != 2 {
		t.Fatalf("calls %v", fake.Get().Calls)
	}
	if v := p.State().Volume; v == nil || *v != 20 || fake.Count("SetVolume") != 0 {
		t.Fatal("volume wrong or changed without a command")
	}
}

func TestEarlyStopDoesNotAdvance(t *testing.T) {
	p, fake := setup(t, fast)
	playAt(t, p, fake, "0:00:30", 30)
	deviceStops(fake)
	waitFor(t, "stopped", func() bool { return p.State().State == stopped })
	settle(t, fake)
	if s := p.State(); s.Index != 0 || len(s.Queue) != 3 || fake.Count("SetAVTransportURI") != 1 || fake.Count("Stop") != 0 {
		t.Fatalf("index %d, queue %d, calls %v", s.Index, len(s.Queue), fake.Get().Calls)
	}
}

func TestZeroPositionAtEndStillAdvances(t *testing.T) {
	p, fake := setup(t, fast)
	playAt(t, p, fake, "0:03:15", 195)
	fake.Set(func(s *renderertest.State) { s.Position = "0:00:00" })
	settle(t, fake)
	if s := p.State(); s.State != playing || s.Position != 195 {
		t.Fatalf("state %s, position %d", s.State, s.Position)
	}
	deviceStops(fake)
	waitFor(t, "second track", func() bool {
		s := p.State()
		return s.Index == 0 && len(s.Queue) == 2 && s.Queue[0].ID == "2" && s.State == playing
	})
}

// A poll that read the old position is still in flight when the user goes back to the start.
func TestSeekToZeroNearEndThenStopDoesNotAdvance(t *testing.T) {
	for name, restart := range map[string]func(*Player) error{
		"seek":     func(p *Player) error { return p.Seek(0) },
		"previous": func(p *Player) error { return p.Control("previous") },
	} {
		t.Run(name, func(t *testing.T) {
			p, fake := setup(t, fast)
			playAt(t, p, fake, "0:03:15", 195)
			held, release := make(chan struct{}), make(chan struct{})
			var once atomic.Bool
			fake.Set(func(s *renderertest.State) {
				s.Hold = func(a string) {
					if a == "GetVolume" && once.CompareAndSwap(false, true) {
						held <- struct{}{}
						<-release
					}
				}
			})
			<-held
			if err := restart(p); err != nil {
				t.Fatal(err)
			}
			close(release)
			waitFor(t, "seek", func() bool { return fake.Get().Seek == "0:00:00" })
			settle(t, fake)
			if got := p.State().Position; got != 0 {
				t.Fatalf("position %d after going to the start", got)
			}
			deviceStops(fake)
			waitFor(t, "stopped", func() bool { return p.State().State == stopped })
			settle(t, fake)
			if fake.Count("SetAVTransportURI") != 1 || p.State().Index != 0 {
				t.Fatalf("advanced: %v", fake.Get().Calls)
			}
		})
	}
}

func TestStopWhilePausedNearEndDoesNotAdvance(t *testing.T) {
	p, fake := setup(t, fast)
	playAt(t, p, fake, "0:03:18", 198)
	if err := p.Control("pause"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "pause", func() bool { return fake.Count("Pause") == 1 })
	settle(t, fake)
	deviceStops(fake)
	waitFor(t, "stopped", func() bool { return p.State().State == stopped })
	settle(t, fake)
	if fake.Count("SetAVTransportURI") != 1 {
		t.Fatalf("calls %v", fake.Get().Calls)
	}
}

func TestTakeover(t *testing.T) {
	p, fake := setup(t, fast)
	playAt(t, p, fake, "0:00:30", 30)
	fake.Set(func(s *renderertest.State) { s.URI = "http://elsewhere/song.mp3" })
	waitFor(t, "stopped", func() bool { return p.State().State == stopped })
	calls := len(fake.Get().Calls)
	p.Control("stop")
	p.Clear()
	settle(t, fake)
	if len(fake.Get().Calls) != calls {
		t.Fatalf("touched a device another app is using: %v", fake.Get().Calls)
	}
}

func TestOldURIDuringGraceIsNotATakeover(t *testing.T) {
	iv := fast
	iv.Grace = time.Minute
	p, fake := setup(t, iv)
	fake.Set(func(s *renderertest.State) { s.StaleURI = "http://elsewhere/old.mp3" })
	if err := p.Play(three(), 0); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "play", func() bool { return fake.Count("Play") == 1 })
	settle(t, fake)
	if s := p.State().State; s != loading {
		t.Fatalf("state %s", s)
	}
	fake.Set(func(s *renderertest.State) { s.StaleURI = "" })
	waitFor(t, "playing", func() bool { return p.State().State == playing })
}

// A poll that saw the end of a track is answered only after the user acted.
func TestCommandWinsOverLatePoll(t *testing.T) {
	for _, action := range []string{"stop", "next"} {
		t.Run(action, func(t *testing.T) {
			p, fake := setup(t, fast)
			playAt(t, p, fake, "0:03:15", 195)
			held, release := make(chan struct{}), make(chan struct{})
			var once atomic.Bool
			fake.Set(func(s *renderertest.State) {
				s.Transport, s.Position = "STOPPED", "0:00:00"
				s.Hold = func(a string) {
					if a == "GetVolume" && once.CompareAndSwap(false, true) {
						held <- struct{}{}
						<-release
					}
				}
			})
			<-held
			// The poll in flight may predate the change above; either way it must be dropped.
			if err := p.Control(action); err != nil {
				t.Fatal(err)
			}
			close(release)
			want, loads := stopped, 1
			if action == "next" {
				want, loads = playing, 2
			}
			waitFor(t, want, func() bool { return p.State().State == want && fake.Count("SetAVTransportURI") == loads })
			settle(t, fake)
			if n := fake.Count("SetAVTransportURI"); n != loads {
				t.Fatalf("%d loads, calls %v", n, fake.Get().Calls)
			}
			if want := loads - 1; p.State().Index != want {
				t.Fatalf("index %d, want %d", p.State().Index, want)
			}
		})
	}
}

// The user stops while the next track is being loaded.
func TestStopDuringAdvance(t *testing.T) {
	p, fake := setup(t, fast)
	playAt(t, p, fake, "0:03:15", 195)
	held, release := make(chan struct{}), make(chan struct{})
	fake.Set(func(s *renderertest.State) {
		s.Transport, s.Position = "STOPPED", "0:00:00"
		s.Hold = func(a string) {
			if a == "SetAVTransportURI" {
				held <- struct{}{}
				<-release
			}
		}
	})
	<-held
	p.Control("stop")
	close(release)
	waitFor(t, "stop sent", func() bool { return fake.Count("Stop") == 1 })
	settle(t, fake)
	if p.State().State != stopped || fake.Count("Play") != 1 {
		t.Fatalf("state %s, calls %v", p.State().State, fake.Get().Calls)
	}
}

func TestThreeFailuresStopTheQueue(t *testing.T) {
	for name, broken := range map[string]func(*renderertest.State){
		"refused":       func(s *renderertest.State) { s.FailSetURI = true },
		"never playing": func(s *renderertest.State) { s.IgnorePlay = true },
	} {
		t.Run(name, func(t *testing.T) {
			iv := fast
			iv.Start = 30 * time.Millisecond
			p, fake := setup(t, iv)
			fake.Set(broken)
			if err := p.Play(append(three(), track("4"), track("5")), 0); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "stopped", func() bool { return p.State().State == stopped })
			settle(t, fake)
			s := p.State()
			if fake.Count("SetAVTransportURI") != 3 || s.Index != 2 || !strings.Contains(s.Error, "Track 3") {
				t.Fatalf("index %d, error %q, calls %v", s.Index, s.Error, fake.Get().Calls)
			}
		})
	}
}

func TestSeekPreviousVolumeRemove(t *testing.T) {
	p, fake := setup(t, fast)
	playAt(t, p, fake, "0:00:30", 30)
	if err := p.Control("previous"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "seek to start", func() bool { return fake.Get().Seek == "0:00:00" })
	if err := p.Seek(65); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "seek", func() bool { return fake.Get().Seek == "0:01:05" })

	var e *Error
	for _, v := range []int{-1, 101} {
		if err := p.SetVolume(v); !errors.As(err, &e) || e.Status != 400 {
			t.Fatalf("volume %d: %v", v, err)
		}
	}
	if err := p.SetVolume(35); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "volume", func() bool { return fake.Get().Volume == "35" })

	q := p.State().Queue
	if err := p.Remove(q[0].EntryID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the next track", func() bool { return strings.Contains(fake.Get().URI, q[1].token) })
	if _, ok := p.Lookup(q[0].token); ok {
		t.Fatal("token of a removed entry still works")
	}
	p.Clear()
	waitFor(t, "stop", func() bool { return fake.Count("Stop") == 1 })
	if s := p.State(); s.Index != -1 || s.Queue == nil || len(s.Queue) != 0 {
		t.Fatalf("after clear: %+v", s)
	}
}

// holdFirstVolume blocks the first UPnP SetVolume until release is closed.
func holdFirstVolume(fake *renderertest.Fake, also func(action string)) (held, release chan struct{}) {
	held, release = make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	fake.Set(func(s *renderertest.State) {
		s.Hold = func(a string) {
			if also != nil {
				also(a)
			}
			if a == "SetVolume" && once.CompareAndSwap(false, true) {
				held <- struct{}{}
				<-release
			}
		}
	})
	return held, release
}

func TestVolume(t *testing.T) {
	for name, tt := range map[string]struct {
		otherInput bool
		volume     int
		command    string // expected on the control port, if any
	}{
		"network input":          {false, 15, ""},
		"other input":            {true, 15, "MV15"},
		"other input, one digit": {true, 5, "MV05"},
	} {
		t.Run(name, func(t *testing.T) {
			p, fake := setup(t, fast)
			fake.Set(func(s *renderertest.State) { s.OtherInput = tt.otherInput })
			if err := p.SetVolume(tt.volume); err != nil {
				t.Fatal(err)
			}
			want := strconv.Itoa(tt.volume)
			waitFor(t, "volume", func() bool { return fake.Get().Volume == want })
			settle(t, fake)
			s := p.State()
			if s.Volume == nil || *s.Volume != tt.volume || s.Error != "" {
				t.Fatalf("volume %v, error %q", s.Volume, s.Error)
			}
			conns, sent := fake.Get().ControlConns, fake.Count(tt.command)
			if tt.command == "" && conns != 0 || tt.command != "" && (conns != 1 || sent != 1) {
				t.Fatalf("%d control connections, calls %v", conns, fake.Get().Calls)
			}
		})
	}
}

func TestVolumeThatCannotBeSet(t *testing.T) {
	p, fake := setup(t, fast)
	fake.Set(func(s *renderertest.State) { s.OtherInput = true })
	fake.Control.Close()
	if err := p.SetVolume(15); err != nil {
		t.Fatal(err)
	}
	const want = "volume change failed: the CEOL did not change its volume"
	waitFor(t, "the error", func() bool { return p.State().Error == want })
	waitFor(t, "the real volume", func() bool { v := p.State().Volume; return v != nil && *v == 20 })
	// A failed volume change does not block playing.
	p.SetVolume(16)
	if err := p.Play(three(), 0); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "playing", func() bool { return p.State().State == playing })
}

func TestVolumeChangesCollapse(t *testing.T) {
	p, fake := setup(t, fast)
	held, release := holdFirstVolume(fake, nil)
	p.SetVolume(10)
	<-held
	for v := 11; v <= 15; v++ {
		p.SetVolume(v)
	}
	close(release)
	waitFor(t, "volume", func() bool { return fake.Get().Volume == "15" })
	settle(t, fake)
	if n := fake.Count("SetVolume"); n != 2 {
		t.Fatalf("%d SetVolume calls, want the first and the latest", n)
	}
}

// Loud playback is the hazard: a volume set before play is in force when the track is loaded.
func TestVolumeIsAppliedBeforePlay(t *testing.T) {
	for name, otherInput := range map[string]bool{"network input": false, "other input": true} {
		t.Run(name, func(t *testing.T) {
			p, fake := setup(t, fast)
			fake.Set(func(s *renderertest.State) { s.OtherInput, s.Volume = otherInput, "50" })
			var atLoad atomic.Value
			held, release := holdFirstVolume(fake, func(a string) {
				if a == "SetAVTransportURI" {
					atLoad.Store(fake.Get().Volume)
				}
			})
			p.SetVolume(40) // in progress
			<-held
			p.SetVolume(30) // pending
			if err := p.Play(three(), 0); err != nil {
				t.Fatal(err)
			}
			p.SetVolume(15) // takes the pending place, ahead of the play
			close(release)
			waitFor(t, "playing", func() bool { return p.State().State == playing })
			if atLoad.Load() != "15" {
				t.Fatalf("volume %v when the track was loaded, calls %v", atLoad.Load(), fake.Get().Calls)
			}
		})
	}
}

func TestDroppedConnectionsDoNotFailCommands(t *testing.T) {
	p, fake := setup(t, fast)
	fake.Set(func(s *renderertest.State) { s.DropIdle = true })
	playAt(t, p, fake, "0:00:30", 30)
	for _, step := range []func() error{
		func() error { return p.Control("pause") },
		func() error { return p.Control("play") },
		func() error { return p.Seek(60) },
		func() error { return p.SetVolume(12) },
		func() error { return p.Control("next") },
		func() error { return p.Control("stop") },
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
		settle(t, fake)
		if s := p.State(); s.Error != "" || !s.Renderer.Online {
			t.Fatalf("error %q, online %v, calls %v", s.Error, s.Renderer.Online, fake.Get().Calls)
		}
	}
	for action, want := range map[string]int{"SetAVTransportURI": 2, "Play": 3, "Pause": 1, "Seek": 1, "SetVolume": 1, "Stop": 1} {
		if got := fake.Count(action); got != want {
			t.Errorf("%s sent %d times, want %d", action, got, want)
		}
	}
}

func TestTranscodedIsNotSeekable(t *testing.T) {
	p, _ := setup(t, fast)
	tr := track("1")
	tr.Transcoded = true
	p.Play([]plex.Track{tr}, 0)
	waitFor(t, "playing", func() bool { return p.State().State == playing })
	if p.State().Seekable || p.Seek(10) == nil {
		t.Fatal("transcoded track is seekable")
	}
}

func TestOfflineAndBack(t *testing.T) {
	p, fake := setup(t, fast)
	playAt(t, p, fake, "0:00:30", 30)
	fake.Set(func(s *renderertest.State) { s.Down = true })
	waitFor(t, "offline", func() bool { return !p.State().Renderer.Online })
	if s := p.State(); s.State != playing || len(s.Queue) != 3 {
		t.Fatalf("state %s, queue %d", s.State, len(s.Queue))
	}
	fake.Set(func(s *renderertest.State) { s.Down, s.Position = false, "0:00:40" })
	waitFor(t, "tracking again", func() bool { s := p.State(); return s.Renderer.Online && s.Position == 40 })
}

func TestNoDevice(t *testing.T) {
	var tries atomic.Int32
	p := New(Options{
		Find:      func(context.Context) (*renderer.Device, error) { tries.Add(1); return nil, errors.New("nothing") },
		Intervals: fast,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.Run(ctx)
	waitFor(t, "retries", func() bool { return tries.Load() > 2 })
	var e *Error
	if err := p.Play(three(), 0); !errors.As(err, &e) || e.Status != 503 {
		t.Fatalf("play: %v", err)
	}
	if s := p.State(); s.Renderer.Online || s.Renderer.Error == "" || s.Volume != nil {
		t.Fatalf("state %+v", s)
	}
}

func TestBaseURLFromRoute(t *testing.T) {
	fake := renderertest.New(t)
	d, err := renderer.Connect(context.Background(), fake.Host())
	if err != nil {
		t.Fatal(err)
	}
	for listen, want := range map[string]string{
		":6060": "http://127.0.0.1:6060", "0.0.0.0:9": "http://127.0.0.1:9", "10.1.2.3:80": "http://10.1.2.3:80",
	} {
		if got, err := New(Options{Listen: listen}).baseURL(d); got != want {
			t.Errorf("listen %s: %s %v", listen, got, err)
		}
	}
}
