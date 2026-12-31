// Package player owns the queue and drives the renderer.
//
// One goroutine (Run) does all device I/O. Commands change the state under the
// mutex, queue the device calls for that goroutine and return at once.
package player

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"plex2ceol/internal/plex"
	"plex2ceol/internal/renderer"
	"plex2ceol/internal/store"
)

const (
	stopped = "stopped"
	loading = "loading"
	playing = "playing"
	paused  = "paused"

	endWindow      = 10 // seconds before the end that still count as the end
	restartAfter   = 3  // seconds after which "previous" restarts the track
	maxFailures    = 3  // tracks in a row
	reconnectAfter = 3  // unanswered polls before looking for the device again
)

type Intervals struct {
	Active, Idle, Retry time.Duration // polling, and searching for a first device
	Grace               time.Duration // after loading, an old URI is not a takeover
	Start               time.Duration // to reach PLAYING
	Stale               time.Duration // after this silence a stop is not a track end
	Heartbeat           time.Duration // between reports of an unchanged track
}

var DefaultIntervals = Intervals{
	Active: time.Second, Idle: 5 * time.Second, Retry: 10 * time.Second,
	Grace: 5 * time.Second, Start: 15 * time.Second, Stale: 30 * time.Second,
	Heartbeat: 10 * time.Second,
}

type Options struct {
	Find      func(context.Context) (*renderer.Device, error)
	PublicURL string // may be empty
	Listen    string
	Intervals Intervals
	Store     *store.Store // nil keeps nothing
	// Report is told what plays; position and duration are in seconds. nil reports nothing.
	Report func(ctx context.Context, trackID, state string, position, duration int) error
}

// Error is a refused command with its HTTP status.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

var (
	errOffline = &Error{http.StatusServiceUnavailable, "the CEOL is not reachable"}
	errEmpty   = &Error{http.StatusConflict, "the queue is empty"}
	errNoEntry = &Error{http.StatusNotFound, "that entry is not in the queue"}
)

type Item struct {
	plex.Track
	EntryID string `json:"entryId"`
	Played  bool   `json:"played"`
	token   string
}

type Renderer struct {
	Online  bool   `json:"online"`
	Name    string `json:"name"`
	Address string `json:"address"`
	Error   string `json:"error"`
}

type State struct {
	Repeat   bool     `json:"repeat"`
	Renderer Renderer `json:"renderer"`
	State    string   `json:"state"`
	Index    int      `json:"index"`
	Position int      `json:"position"`
	Duration int      `json:"duration"`
	Seekable bool     `json:"seekable"`
	Volume   *int     `json:"volume"`
	Queue    []Item   `json:"queue"`
	QueueRev int64    `json:"queueRev"` // changes with the content of Queue
	Error    string   `json:"error"`
}

type op func(context.Context, *renderer.Device)

type Player struct {
	opt  Options
	wake chan struct{}

	mu       sync.Mutex
	dev      *renderer.Device
	online   bool
	devErr   string
	unheard  int // unanswered polls in a row
	queue    []Item
	queueRev int64
	repeat   bool
	index    int
	state    string // anything but stopped means we are managing the device
	position int
	duration int
	volume   *int
	// One volume change waits in ops at most; it sends the latest wanted value.
	volumeWanted int
	volumeQueued bool
	errMsg       string
	lastID       int
	ops          []op
	gen          uint64 // bumped by every command; a poll that started before is dropped
	loadID       uint64 // identifies the track being loaded
	failures     int
	loadedAt     time.Time
	playedAt     time.Time
	started      bool // the loaded track has reached PLAYING

	// Saving. saveMu keeps writes in the order of their snapshots.
	saveMu  sync.Mutex
	dirtied chan struct{}
	dirty   bool
	content int64        // bumped when tracks are added or removed
	plays   []store.Play // history not yet written
}

func New(opt Options) *Player {
	return &Player{
		opt: opt, wake: make(chan struct{}, 1), dirtied: make(chan struct{}, 1), index: -1, state: stopped, devErr: "looking for the CEOL",
		// Random, so a page left open over a restart cannot match by accident; small enough for JavaScript.
		queueRev: mrand.Int64N(1 << 52),
	}
}

// Run talks to the device until ctx ends. It leaves the device as it is.
func (p *Player) Run(ctx context.Context) {
	// Saving has its own goroutine, so a slow disk delays neither commands nor polls.
	// So has reporting, for a slow Plex.
	var side sync.WaitGroup
	defer side.Wait()
	if p.opt.Report != nil {
		side.Go(func() { p.report(ctx) })
	}
	side.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-p.dirtied:
				p.Flush()
			}
		}
	})
	for {
		wait := p.step(ctx)
		select {
		case <-ctx.Done():
			return
		case <-p.wake:
		case <-time.After(wait):
		}
	}
}

func (p *Player) step(ctx context.Context) time.Duration {
	p.mu.Lock()
	dev, unheard := p.dev, p.unheard
	p.mu.Unlock()
	if dev == nil || unheard >= reconnectAfter {
		if dev = p.connect(ctx); dev == nil {
			return p.opt.Intervals.Retry
		}
	}
	for ctx.Err() == nil {
		p.mu.Lock()
		if len(p.ops) == 0 {
			p.mu.Unlock()
			break
		}
		next := p.ops[0]
		p.ops = p.ops[1:]
		p.mu.Unlock()
		next(ctx, dev)
	}
	p.poll(ctx, dev)

	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case len(p.ops) > 0:
		return 0
	case p.state == stopped:
		return p.opt.Intervals.Idle
	}
	return p.opt.Intervals.Active
}

// connect returns the device to use: a newly found one, else the previous one.
func (p *Player) connect(ctx context.Context) *renderer.Device {
	dev, err := p.opt.Find(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.unheard = 0
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("cannot find the renderer", "error", err)
		}
		p.online, p.devErr = false, "cannot find the CEOL"
		return p.dev
	}
	slog.Info("renderer found", "name", dev.Name, "address", dev.Address)
	p.dev, p.online, p.devErr = dev, true, ""
	return dev
}

func (p *Player) poll(ctx context.Context, dev *renderer.Device) {
	p.mu.Lock()
	gen, pending := p.gen, len(p.ops) > 0
	p.mu.Unlock()
	if pending {
		return
	}

	// Position first: a track ending between the two calls must not leave
	// state PLAYING with position 0, which would look like an early stop.
	uri, position, duration, err := dev.Position(ctx)
	var transport string
	var volume int
	var volumeErr error
	if err == nil {
		transport, err = dev.State(ctx)
	}
	if err == nil {
		volume, volumeErr = dev.Volume(ctx)
	}
	if ctx.Err() != nil {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil && !renderer.IsFault(err) {
		if p.online {
			slog.Warn("renderer does not answer", "error", err)
		}
		p.online, p.devErr = false, "the CEOL does not answer"
		p.unheard++
		return
	}
	p.online, p.devErr, p.unheard = true, "", 0
	if gen != p.gen || err != nil {
		return
	}
	if volumeErr == nil {
		p.volume = &volume
	}
	p.apply(transport, uri, position, duration)
}

// apply follows what the device reports. Called with the lock held.
func (p *Player) apply(transport, uri string, position, duration int) {
	if p.state == stopped {
		return
	}
	cur := p.queue[p.index]
	if (transport == "PLAYING" && p.state != playing) || (transport == "PAUSED_PLAYBACK" && p.state != paused) {
		slog.Info("renderer playback changed", "track", cur.ID, "entry", cur.EntryID, "previous", p.state, "transport", transport, "position", position, "duration", duration)
	}
	if uri != "" && !strings.Contains(uri, cur.token) {
		if time.Since(p.loadedAt) >= p.opt.Intervals.Grace {
			slog.Info("another app took over the renderer", "track", cur.ID, "entry", cur.EntryID, "position", p.position, "transport", transport)
			p.halt() // hands off: no command is sent
		}
		return
	}
	switch transport {
	case "PLAYING", "PAUSED_PLAYBACK":
		p.state = paused
		if transport == "PLAYING" {
			p.state, p.playedAt = playing, time.Now()
			if !p.started {
				p.markStarted()
			}
		}
		p.failures = 0
		// Some devices report 0 while still PLAYING at the very end of a track.
		// A seek to 0 has cleared p.position already, so it is not held back.
		if transport != "PLAYING" || position != 0 || !p.nearEnd() {
			p.position = position
		}
		if cur.Duration == 0 && duration > 0 {
			p.duration = duration
		}
		return
	case "STOPPED", "NO_MEDIA_PRESENT":
		if p.state == loading {
			break
		}
		ended := p.state == playing && time.Since(p.playedAt) < p.opt.Intervals.Stale &&
			(p.duration == 0 || p.nearEnd())
		slog.Info("renderer stopped playback", "track", cur.ID, "entry", cur.EntryID, "state", p.state, "transport", transport, "position", p.position, "reported_position", position, "duration", p.duration, "since_playing", time.Since(p.playedAt), "ended", ended, "repeat", p.repeat, "index", p.index, "queue_length", len(p.queue))
		if !ended {
			slog.Warn("playback stopped before a confirmed track end", "track", cur.ID, "position", p.position, "duration", p.duration)
			p.halt()
		} else if p.repeat {
			p.load((p.index + 1) % len(p.queue))
		} else {
			p.queue = slices.Delete(p.queue, p.index, p.index+1)
			p.edited()
			if p.index < len(p.queue) {
				p.load(p.index)
			} else {
				p.halt()
				p.index = -1
			}
		}
		return
	}
	if p.state == loading && time.Since(p.loadedAt) >= p.opt.Intervals.Start {
		p.fail(cur, "it did not start playing")
	}
}

// The methods below, down to the commands, are called with the lock held.

// nearEnd is false when the duration is unknown.
func (p *Player) nearEnd() bool { return p.duration > 0 && p.position >= p.duration-endWindow }

// touch asks the saver to write.
func (p *Player) touch() {
	p.dirty = true
	select {
	case p.dirtied <- struct{}{}:
	default:
	}
}

// edited marks a change of the tracks in the queue.
func (p *Player) edited() {
	p.queueRev++
	p.content++
	p.touch()
}

// markStarted records that the current track really started.
func (p *Player) markStarted() {
	p.started = true
	item := &p.queue[p.index]
	if !item.Played {
		item.Played = true
		p.queueRev++
	}
	p.plays = append(p.plays, store.Play{Track: item.Track, PlayedAt: time.Now().UTC()})
	p.touch()
}

func (p *Player) send(f op) {
	p.ops = append(p.ops, f)
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// call queues one device command and records its failure.
func (p *Player) call(what string, f func(context.Context, *renderer.Device) error) {
	p.send(func(ctx context.Context, dev *renderer.Device) {
		if err := f(ctx, dev); err != nil && ctx.Err() == nil {
			slog.Warn(what+" failed", "error", err)
			p.mu.Lock()
			defer p.mu.Unlock()
			p.errMsg = what + " failed: " + renderer.Reason(err)
		}
	})
}

func (p *Player) load(i int) {
	item := p.queue[i]
	slog.Info("loading queue track", "track", item.ID, "entry", item.EntryID, "title", item.Title, "index", i, "queue_length", len(p.queue), "transcoded", item.Transcoded)
	p.index, p.state, p.position, p.duration = i, loading, 0, item.Duration
	p.started = false
	p.touch()
	p.loadID++
	id := p.loadID
	p.send(func(ctx context.Context, dev *renderer.Device) { p.start(ctx, dev, id, item) })
}

// halt forgets the current playback without touching the device.
func (p *Player) halt() {
	slog.Info("playback halted", "previous", p.state, "index", p.index, "position", p.position, "duration", p.duration, "failures", p.failures)
	p.state, p.position = stopped, 0
	p.loadID++
}

func (p *Player) stop() {
	if p.state == stopped {
		return
	}
	p.halt()
	p.send(func(ctx context.Context, dev *renderer.Device) {
		// A fault here means it was not playing, which is what was wanted.
		if err := dev.Stop(ctx); err != nil && !renderer.IsFault(err) && ctx.Err() == nil {
			slog.Warn("stop failed", "error", err)
			p.mu.Lock()
			defer p.mu.Unlock()
			p.errMsg = "stop failed: " + renderer.Reason(err)
		}
	})
}

func (p *Player) fail(item Item, why string) {
	p.errMsg = fmt.Sprintf("could not play %q: %s", item.Title, why)
	slog.Warn(p.errMsg)
	p.failures++
	if p.failures >= maxFailures || p.index+1 >= len(p.queue) {
		p.stop()
		return
	}
	p.load(p.index + 1)
}

// start runs on the Run goroutine, without the lock.
func (p *Player) start(ctx context.Context, dev *renderer.Device, id uint64, item Item) {
	current := func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return id == p.loadID
	}
	if !current() {
		return
	}
	base, err := p.baseURL(dev)
	if err == nil {
		art := item.AlbumID
		if art == "" {
			art = item.ID
		}
		err = dev.SetURI(ctx, base+"/stream/"+item.token+"."+item.Ext, renderer.Metadata{
			Title: item.Title, Artist: item.Artist, Album: item.Album,
			ArtURL: base + "/art/" + art, Mime: item.Mime, Duration: item.Duration,
		})
	}
	if err == nil && current() {
		err = dev.Play(ctx)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if id != p.loadID || ctx.Err() != nil {
		return
	}
	if err != nil {
		slog.Warn("loading failed", "error", err)
		p.fail(item, renderer.Reason(err))
		return
	}
	slog.Info("renderer accepted playback", "track", item.ID, "entry", item.EntryID)
	p.loadedAt = time.Now()
}

func (p *Player) baseURL(dev *renderer.Device) (string, error) {
	if p.opt.PublicURL != "" {
		return p.opt.PublicURL, nil
	}
	host, port, err := net.SplitHostPort(p.opt.Listen)
	if err != nil {
		return "", err
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		if host, err = dev.LocalIP(); err != nil {
			return "", err
		}
	}
	return "http://" + net.JoinHostPort(host, port), nil
}

// Commands.

// command locks for a user command and returns the unlock.
func (p *Player) command() func() {
	p.mu.Lock()
	p.gen++
	return p.mu.Unlock
}

// userLoad is a load the user asked for: earlier errors no longer count.
func (p *Player) userLoad(i int) {
	p.errMsg, p.failures = "", 0
	p.load(i)
}

func (p *Player) newItems(tracks []plex.Track) []Item {
	items := make([]Item, len(tracks))
	for i, t := range tracks {
		p.lastID++
		items[i] = Item{Track: t, EntryID: strconv.Itoa(p.lastID), token: rand.Text()}
	}
	return items
}

func (p *Player) find(entryID string) int {
	return slices.IndexFunc(p.queue, func(it Item) bool { return it.EntryID == entryID })
}

func (p *Player) seekable() bool {
	return (p.state == playing || p.state == paused) && !p.queue[p.index].Transcoded
}

// Play replaces the queue.
func (p *Player) Play(tracks []plex.Track, start int) error {
	defer p.command()()
	if start < 0 || start >= len(tracks) {
		return &Error{http.StatusBadRequest, "start is outside the list"}
	}
	if p.dev == nil {
		return errOffline
	}
	p.queue = p.newItems(tracks)
	p.edited()
	p.userLoad(start)
	return nil
}

func (p *Player) Append(tracks []plex.Track) {
	defer p.command()()
	p.queue = append(p.queue, p.newItems(tracks)...)
	p.edited()
}

func (p *Player) Remove(entryID string) error {
	defer p.command()()
	i := p.find(entryID)
	if i < 0 {
		return errNoEntry
	}
	p.queue = slices.Delete(p.queue, i, i+1)
	p.edited()
	switch {
	case i < p.index:
		p.index--
	case i == p.index:
		if (p.state == playing || p.state == loading) && i < len(p.queue) {
			p.userLoad(i)
		} else {
			p.stop()
		}
		p.index = min(p.index, len(p.queue)-1)
	}
	return nil
}

func (p *Player) Clear() {
	defer p.command()()
	p.stop()
	p.queue, p.index, p.errMsg = nil, -1, ""
	p.edited()
}

// Control runs play, pause, stop, next or previous.
func (p *Player) Control(action string) error {
	defer p.command()()
	slog.Info("playback command", "action", action, "state", p.state, "index", p.index)
	switch action {
	case "play", "pause", "stop", "next", "previous":
	default:
		return &Error{http.StatusBadRequest, "unknown action"}
	}
	if p.dev == nil {
		return errOffline
	}
	switch action {
	case "play":
		switch p.state {
		case paused:
			p.state = playing
			p.call("play", func(ctx context.Context, d *renderer.Device) error { return d.Play(ctx) })
		case stopped:
			if len(p.queue) == 0 {
				return errEmpty
			}
			p.userLoad(max(p.index, 0))
		}
	case "pause":
		if p.state == playing || p.state == loading {
			if p.state == playing {
				p.state = paused
			}
			p.call("pause", func(ctx context.Context, d *renderer.Device) error { return d.Pause(ctx) })
		}
	case "stop":
		p.errMsg = ""
		p.stop()
	case "next":
		if p.index+1 >= len(p.queue) {
			return &Error{http.StatusConflict, "there is no next track"}
		}
		p.userLoad(p.index + 1)
	case "previous":
		if len(p.queue) == 0 {
			return errEmpty
		}
		if p.position > restartAfter && p.seekable() {
			p.seek(0)
		} else {
			p.userLoad(max(p.index-1, 0))
		}
	}
	return nil
}

func (p *Player) Jump(entryID string) error {
	defer p.command()()
	i := p.find(entryID)
	if i < 0 {
		return errNoEntry
	}
	if p.dev == nil {
		return errOffline
	}
	p.userLoad(i)
	return nil
}

// Shuffle reorders the entries after the current one, or all without one.
// Like Move it sends nothing to the device: the next track is picked when it is due.
func (p *Player) SetRepeat(enabled bool) {
	defer p.command()()
	p.repeat = enabled
}

func (p *Player) Shuffle() error {
	defer p.command()()
	rest := p.queue[p.index+1:]
	if len(rest) < 2 {
		return &Error{http.StatusConflict, "there are fewer than two entries to shuffle"}
	}
	mrand.Shuffle(len(rest), func(i, j int) { rest[i], rest[j] = rest[j], rest[i] })
	p.edited()
	return nil
}

// Move puts an entry "up", "down", to the "bottom" or to the "top", which is
// right after the current entry, so that it plays next.
func (p *Player) Move(entryID, to string) error {
	defer p.command()()
	i := p.find(entryID)
	if i < 0 {
		return errNoEntry
	}
	var j int
	switch to {
	case "up":
		j = max(i-1, 0)
	case "down":
		j = min(i+1, len(p.queue)-1)
	case "bottom":
		j = len(p.queue) - 1
	case "top":
		switch {
		case p.index < 0 || i == p.index:
			j = 0
		case i > p.index:
			j = p.index + 1
		default:
			j = p.index // the current entry moves down by one when this one leaves
		}
	default:
		if !strings.HasPrefix(to, "before:") {
			return &Error{http.StatusBadRequest, `"to" must be top, up, down, bottom or before:<entryId>`}
		}
		j = p.find(strings.TrimPrefix(to, "before:"))
		if j < 0 {
			return errNoEntry
		}
		if i < j {
			j--
		}
	}
	if i == j {
		return nil
	}
	current := ""
	if p.index >= 0 {
		current = p.queue[p.index].EntryID
	}
	item := p.queue[i]
	p.queue = slices.Insert(slices.Delete(p.queue, i, i+1), j, item)
	if current != "" {
		p.index = p.find(current)
	}
	p.edited()
	return nil
}

func (p *Player) seek(seconds int) {
	p.position = seconds
	p.call("seek", func(ctx context.Context, d *renderer.Device) error { return d.Seek(ctx, seconds) })
}

func (p *Player) Seek(seconds int) error {
	defer p.command()()
	if !p.seekable() {
		return &Error{http.StatusConflict, "seeking is not possible now (not playing, or a transcoded track)"}
	}
	if seconds < 0 || p.duration > 0 && seconds > p.duration {
		return &Error{http.StatusBadRequest, "position is outside the track"}
	}
	p.seek(seconds)
	return nil
}

func (p *Player) SetVolume(volume int) error {
	defer p.command()()
	if volume < 0 || volume > 100 {
		return &Error{http.StatusBadRequest, "volume must be between 0 and 100"}
	}
	if p.dev == nil {
		return errOffline
	}
	p.volume, p.volumeWanted = &volume, volume
	// A pending change keeps its place, so it still runs before a play queued after it.
	if !p.volumeQueued {
		p.volumeQueued = true
		p.call("volume change", func(ctx context.Context, d *renderer.Device) error {
			p.mu.Lock()
			wanted := p.volumeWanted
			p.volumeQueued = false
			p.mu.Unlock()
			return d.SetVolume(ctx, wanted)
		})
	}
	return nil
}

// Persistence.

// Restore loads the saved queue without playing it: nothing is sent to the
// device. Call it before Run.
func (p *Player) Restore() error {
	q, err := p.opt.Store.Load()
	if err != nil {
		return err
	}
	tracks := make([]plex.Track, len(q.Entries))
	for i, e := range q.Entries {
		tracks[i] = e.Track
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queue = p.newItems(tracks)
	for i, e := range q.Entries {
		p.queue[i].Played = e.Played
	}
	p.index = max(-1, min(q.Index, len(p.queue)-1))
	return nil
}

// Flush writes what is unsaved. A failed write is tried again with the next change.
func (p *Player) Flush() {
	if p.opt.Store == nil {
		return
	}
	p.saveMu.Lock()
	defer p.saveMu.Unlock()
	p.mu.Lock()
	if !p.dirty {
		p.mu.Unlock()
		return
	}
	items, plays := slices.Clone(p.queue), p.plays
	q := store.Queue{Content: p.content, Index: p.index}
	p.plays, p.dirty = nil, false
	p.mu.Unlock()

	for _, it := range items {
		q.Entries = append(q.Entries, store.Entry{Track: it.Track, Played: it.Played})
	}
	if err := p.opt.Store.Save(q, plays); err != nil {
		slog.Error("cannot save the queue and history", "error", err)
		p.mu.Lock()
		defer p.mu.Unlock()
		p.plays, p.dirty = append(plays, p.plays...), true
	}
}

// History returns one page of what was played, newest first, and the total.
func (p *Player) History(ctx context.Context, offset, limit int) ([]store.Play, int, error) {
	if p.opt.Store == nil {
		return []store.Play{}, 0, nil
	}
	return p.opt.Store.History(ctx, offset, limit)
}

// Lookup finds the track of a stream token.
func (p *Player) Lookup(token string) (plex.Track, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, it := range p.queue {
		if it.token == token {
			return it.Track, true
		}
	}
	return plex.Track{}, false
}

func (p *Player) State() State {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := State{
		Renderer: Renderer{Online: p.online, Error: p.devErr},
		State:    p.state, Index: p.index, Position: p.position, Seekable: p.seekable(),
		Repeat: p.repeat, Volume: p.volume, Queue: append([]Item{}, p.queue...), QueueRev: p.queueRev, Error: p.errMsg,
	}
	if p.index >= 0 {
		s.Duration = p.queue[p.index].Duration
		if s.Duration == 0 {
			s.Duration = p.duration
		}
	}
	if p.dev != nil {
		s.Renderer.Name, s.Renderer.Address = p.dev.Name, p.dev.Address
	}
	return s
}
