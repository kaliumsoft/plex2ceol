package player

import (
	"context"
	"log/slog"
	"time"

	"plex2ceol/internal/plex"
)

// playback is what is reported about one load of a track.
type playback struct {
	load               uint64
	track, state       string
	position, duration int
}

// playback is false unless a track that really started is playing or paused.
func (p *Player) playback() (playback, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.started || p.state != playing && p.state != paused {
		return playback{}, false
	}
	t := p.queue[p.index]
	duration := t.Duration
	if duration == 0 {
		duration = p.duration
	}
	return playback{p.loadID, t.ID, p.state, p.position, duration}, true
}

// report passes on what plays until ctx ends. It sends without the lock.
func (p *Player) report(ctx context.Context) {
	tick := time.NewTicker(p.opt.Intervals.Active)
	defer tick.Stop()
	var last playback // as last seen; halt forgets the position
	var sent time.Time
	reported, failing := false, false // a track is reported and not yet stopped; an outage is logged
	send := func(ctx context.Context, s playback) {
		err := p.opt.Report(ctx, s.track, s.state, s.position, s.duration)
		if err != nil && !failing {
			// Not the error itself: a transport error carries the URL.
			slog.Warn("cannot report playback to Plex", "error", plex.Message(err))
		}
		failing = err != nil
	}
	for {
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
		if ctx.Err() != nil {
			break
		}
		now, ok := p.playback()
		if reported && (!ok || now.load != last.load) {
			last.state = stopped
			send(ctx, last)
			reported = false
		}
		if !ok {
			continue
		}
		if !reported || now.state != last.state || time.Since(sent) >= p.opt.Intervals.Heartbeat {
			send(ctx, now)
			sent, reported = time.Now(), true
		}
		last = now
	}
	if reported {
		final, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		last.state = stopped
		send(final, last)
	}
}
