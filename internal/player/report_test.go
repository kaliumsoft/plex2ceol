package player

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"plex2ceol/internal/renderer/renderertest"
)

type reports struct {
	mu  sync.Mutex
	got []string // track, state, position and duration
}

func (r *reports) report(ctx context.Context, trackID, state string, position, duration int) error {
	if err := ctx.Err(); err != nil {
		return err // Plex would not get it
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, fmt.Sprintf("%s %s %d/%d", trackID, state, position, duration))
	return nil
}

func (r *reports) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.got)
}

func (r *reports) wait(t *testing.T, want string) {
	t.Helper()
	waitFor(t, want, func() bool { return slices.Contains(r.all(), want) })
}

func reporting(t *testing.T, heartbeat time.Duration, f func(context.Context, string, string, int, int) error) (*Player, *renderertest.Fake, func()) {
	t.Helper()
	iv := fast
	iv.Heartbeat = heartbeat
	fake := renderertest.New(t)
	p, stop := run(t, iv, nil, fake, func(o *Options) { o.Report = f })
	stop = sync.OnceFunc(stop)
	t.Cleanup(stop)
	return p, fake, stop
}

func TestReportPlayback(t *testing.T) {
	r := &reports{}
	p, fake, _ := reporting(t, time.Minute, r.report)
	if err := p.Play(three(), 0); err != nil {
		t.Fatal(err)
	}
	r.wait(t, "1 playing 0/200") // at once, not after the heartbeat
	fake.Set(func(s *renderertest.State) { s.Position = "0:03:15" })
	waitFor(t, "position", func() bool { return p.State().Position == 195 })
	settle(t, fake)
	if got := r.all(); len(got) != 1 {
		t.Fatalf("reports before the heartbeat: %q", got)
	}
	p.Control("pause")
	r.wait(t, "1 paused 195/200")
	p.Control("play")
	r.wait(t, "1 playing 195/200")
	waitFor(t, "playing", func() bool { return fake.Get().Transport == "PLAYING" })
	settle(t, fake)

	deviceStops(fake) // the track ends
	r.wait(t, "2 playing 0/200")
	fake.Set(func(s *renderertest.State) { s.Position = "0:00:30" })
	waitFor(t, "position", func() bool { return p.State().Position == 30 })
	settle(t, fake)
	p.Control("stop")
	r.wait(t, "2 stopped 30/200")

	want := []string{"1 playing 0/200", "1 paused 195/200", "1 playing 195/200", "1 stopped 195/200", "2 playing 0/200", "2 stopped 30/200"}
	if got := r.all(); !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestReportHeartbeatAndShutdown(t *testing.T) {
	r := &reports{}
	p, fake, stop := reporting(t, 5*time.Millisecond, r.report)
	playAt(t, p, fake, "0:00:30", 30)
	waitFor(t, "repeated reports", func() bool {
		n := 0
		for _, s := range r.all() {
			if s == "1 playing 30/200" {
				n++
			}
		}
		return n >= 3
	})
	stop()
	if got := r.all(); got[len(got)-1] != "1 stopped 30/200" {
		t.Fatalf("after the end of Run: %q", got)
	}
}

func TestBlockedReportDoesNotBlockThePlayer(t *testing.T) {
	entered, release := make(chan struct{}, 1), make(chan struct{})
	p, fake, _ := reporting(t, time.Minute, func(context.Context, string, string, int, int) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return nil
	})
	defer close(release) // before the cleanup waits for Run
	playAt(t, p, fake, "0:00:30", 30)
	<-entered
	done := make(chan error, 1)
	go func() { done <- p.Control("next") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a command waits for the report")
	}
	waitFor(t, "next track", func() bool { s := p.State(); return s.Index == 1 && s.State == playing })
}

func TestReportFailureIsLoggedOnceWithoutTheURL(t *testing.T) {
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(old)
	calls := make(chan struct{}, 100)
	p, fake, stop := reporting(t, time.Millisecond, func(context.Context, string, string, int, int) error {
		select {
		case calls <- struct{}{}:
		default:
		}
		return errors.New(`Get "http://plex.internal/:/timeline": refused`)
	})
	playAt(t, p, fake, "0:00:30", 30)
	for range 3 {
		<-calls
	}
	if s := p.State(); s.State != playing || s.Error != "" {
		t.Fatalf("state %s, error %q", s.State, s.Error)
	}
	stop()
	if text := log.String(); strings.Count(text, "cannot report playback") != 1 || strings.Contains(text, "plex.internal") {
		t.Fatalf("log: %s", text)
	}
}
