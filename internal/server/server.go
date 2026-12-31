// Package server is the HTTP API, the stream and art proxy and the web UI.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"plex2ceol/internal/player"
	"plex2ceol/internal/plex"
)

const (
	maxBody  = 64 << 10
	maxIDs   = 1000
	maxLimit = 1000
)

type server struct {
	plex   *plex.Client
	player *player.Player
}

func New(px *plex.Client, pl *player.Player, web fs.FS) http.Handler {
	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusForbidden, "cross-origin request refused")
	}))
	return cop.Handler(routes(px, pl, web))
}

// Ingress accepts authenticated requests only from Supervisor's ingress proxy.
// Direct LAN requests keep New's cross-origin protection on the normal port.
func Ingress(px *plex.Client, pl *player.Player, web fs.FS) http.Handler {
	handler := routes(px, pl, web)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || host != "172.30.32.2" {
			http.Error(w, "Supervisor ingress only", http.StatusForbidden)
			return
		}
		handler.ServeHTTP(w, r)
	})
}

func routes(px *plex.Client, pl *player.Player, web fs.FS) http.Handler {
	s := &server{px, pl}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("GET /api/state", s.state)
	mux.HandleFunc("GET /api/libraries", s.libraries)
	mux.HandleFunc("GET /api/libraries/{id}/artists", list(s.plex.Artists))
	mux.HandleFunc("GET /api/libraries/{id}/albums", s.albums)
	mux.HandleFunc("GET /api/libraries/{id}/playlists", listAll(s.plex.Playlists))
	mux.HandleFunc("GET /api/libraries/{id}/genres", listAll(s.plex.Genres))
	mux.HandleFunc("GET /api/playlists/{id}/tracks", s.playlistTracks)
	mux.HandleFunc("GET /api/artists/{id}/albums", s.artistAlbums)
	mux.HandleFunc("GET /api/albums/{id}/tracks", s.albumTracks)
	mux.HandleFunc("GET /api/search", s.search)
	mux.HandleFunc("GET /api/history", s.history)
	mux.HandleFunc("POST /api/play", s.play)
	mux.HandleFunc("POST /api/queue", s.enqueue)
	mux.HandleFunc("POST /api/queue/playlist", s.savePlaylist)
	mux.HandleFunc("POST /api/queue/shuffle", s.shuffle)
	mux.HandleFunc("POST /api/queue/repeat", s.repeat)
	mux.HandleFunc("POST /api/queue/{entryId}/move", s.move)
	mux.HandleFunc("DELETE /api/queue/{entryId}", s.remove)
	mux.HandleFunc("DELETE /api/queue", s.clear)
	mux.HandleFunc("POST /api/control", s.control)
	mux.HandleFunc("POST /api/jump", s.jump)
	mux.HandleFunc("POST /api/seek", s.seek)
	mux.HandleFunc("POST /api/volume", s.volume)
	mux.HandleFunc("GET /stream/{file}", s.stream)
	mux.HandleFunc("GET /art/{id}", art(s.plex.Art))
	mux.HandleFunc("GET /art/playlist/{id}", art(s.plex.PlaylistArt))
	mux.Handle("GET /", http.FileServerFS(web))

	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func fail(w http.ResponseWriter, r *http.Request, err error) {
	var pe *player.Error
	switch {
	case errors.As(err, &pe):
		writeError(w, pe.Status, pe.Message)
	case errors.Is(err, plex.ErrNotFound):
		writeError(w, http.StatusNotFound, plex.Message(err))
	default:
		if r.Context().Err() == nil { // else the browser just left
			slog.Warn("Plex request failed", "error", err)
		}
		writeError(w, http.StatusBadGateway, plex.Message(err))
	}
}

func isID(s string) bool {
	return s != "" && len(s) <= 20 && !strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' })
}

func pathID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !isID(id) {
		writeError(w, http.StatusBadRequest, "ids are numbers")
		return "", false
	}
	return id, true
}

func queryInt(r *http.Request, name string, def, lo, hi int) (int, bool) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return def, true
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= lo && n <= hi
}

func body(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

func (s *server) state(w http.ResponseWriter, r *http.Request) {
	st := s.player.State()
	// The page has this queue already. It can be large and the page polls every second.
	if r.URL.Query().Get("rev") == strconv.FormatInt(st.QueueRev, 10) {
		st.Queue = nil
	}
	s.writeState(w, st)
}

// reply answers a command with the new state.
func (s *server) reply(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		fail(w, r, err)
		return
	}
	s.writeState(w, s.player.State())
}

func (s *server) writeState(w http.ResponseWriter, st player.State) {
	type status struct {
		Online bool   `json:"online"`
		Error  string `json:"error"`
	}
	online, msg := s.plex.Status()
	writeJSON(w, http.StatusOK, struct {
		player.State
		Plex status `json:"plex"`
	}{st, status{online, msg}})
}

func (s *server) libraries(w http.ResponseWriter, r *http.Request) {
	libs, err := s.plex.Libraries(r.Context())
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, libs)
}

// paging reads offset and limit.
func paging(w http.ResponseWriter, r *http.Request) (offset, limit int, ok bool) {
	offset, ok1 := queryInt(r, "offset", 0, 0, 1<<30)
	limit, ok2 := queryInt(r, "limit", 100, 1, maxLimit)
	if !ok1 || !ok2 {
		writeError(w, http.StatusBadRequest, "invalid offset or limit")
		return 0, 0, false
	}
	return offset, limit, true
}

func list[T any](fetch func(ctx context.Context, library string, offset, limit int) ([]T, int, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		offset, limit, ok := paging(w, r)
		if !ok {
			return
		}
		items, total, err := fetch(r.Context(), id, offset, limit)
		if err != nil {
			fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
	}
}

func listAll[T any](fetch func(ctx context.Context, library string) ([]T, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		out, err := fetch(r.Context(), id)
		if err != nil {
			fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": out})
	}
}

func (s *server) albums(w http.ResponseWriter, r *http.Request) {
	genre := r.URL.Query().Get("genre")
	if genre != "" && !isID(genre) {
		writeError(w, http.StatusBadRequest, "ids are numbers")
		return
	}
	list(func(ctx context.Context, library string, offset, limit int) ([]plex.Album, int, error) {
		return s.plex.Albums(ctx, library, genre, offset, limit)
	})(w, r)
}

func (s *server) playlistTracks(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	offset, limit, ok := paging(w, r)
	if !ok {
		return
	}
	playlist, err := s.plex.Playlist(r.Context(), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	tracks, total, err := s.plex.PlaylistTracks(r.Context(), id, offset, limit)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"playlist": playlist, "items": tracks, "total": total})
}

func (s *server) artistAlbums(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	artist, albums, err := s.plex.ArtistAlbums(r.Context(), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"artist": artist, "items": albums})
}

func (s *server) albumTracks(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	album, tracks, err := s.plex.AlbumTracks(r.Context(), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"album": album, "items": tracks})
}

func (s *server) search(w http.ResponseWriter, r *http.Request) {
	library := r.URL.Query().Get("library")
	if !isID(library) {
		writeError(w, http.StatusBadRequest, "library is required")
		return
	}
	results, err := s.plex.Search(r.Context(), library, strings.TrimSpace(r.URL.Query().Get("q")))
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, results)
}

func (s *server) history(w http.ResponseWriter, r *http.Request) {
	offset, limit, ok := paging(w, r)
	if !ok {
		return
	}
	plays, total, err := s.player.History(r.Context(), offset, limit)
	if err != nil {
		if r.Context().Err() == nil {
			slog.Warn("cannot read the history", "error", err)
		}
		writeError(w, http.StatusInternalServerError, "cannot read the history")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": plays, "total": total})
}

// pageFunc returns one page of a track source and the size of the source.
type pageFunc func(ctx context.Context, offset, limit int) ([]plex.Track, int, error)

// pick takes at most maxIDs tracks: from start on, or at random from the whole source.
func pick(ctx context.Context, fetch pageFunc, start int, shuffle bool) ([]plex.Track, error) {
	if shuffle {
		start = 0
	}
	tracks, total, err := fetch(ctx, start, maxIDs)
	if err != nil {
		return nil, err
	}
	if shuffle {
		// Shuffled here: Plex's random order need not stay the same between pages.
		for offset := maxIDs; offset < total; offset += maxIDs {
			page, _, err := fetch(ctx, offset, maxIDs)
			if err != nil {
				return nil, err
			}
			tracks = append(tracks, page...)
		}
		rand.Shuffle(len(tracks), func(i, j int) { tracks[i], tracks[j] = tracks[j], tracks[i] })
		tracks = tracks[:min(len(tracks), maxIDs)]
	}
	switch {
	case len(tracks) > 0:
		return tracks, nil
	case total > 0 && start >= total:
		return nil, &player.Error{Status: http.StatusBadRequest, Message: "start is outside the list"}
	}
	return nil, &player.Error{Status: http.StatusConflict, Message: "there are no tracks to play"}
}

// tracks loads what a play or queue request names. start is the index in the
// result to play first.
func (s *server) tracks(w http.ResponseWriter, r *http.Request) (tracks []plex.Track, start int, ok bool) {
	var req struct {
		TrackIDs   []string `json:"trackIds"`
		PlaylistID string   `json:"playlistId"`
		ArtistID   string   `json:"artistId"`
		Library    string   `json:"library"`
		GenreID    string   `json:"genreId"`
		Start      int      `json:"start"`
		Shuffle    bool     `json:"shuffle"`
	}
	if !body(w, r, &req) {
		return nil, 0, false
	}
	byIDs, byPlaylist, byArtist, byGenre := req.TrackIDs != nil, req.PlaylistID != "", req.ArtistID != "", req.Library != "" || req.GenreID != ""
	sources := 0
	for _, given := range []bool{byIDs, byPlaylist, byArtist, byGenre} {
		if given {
			sources++
		}
	}
	bad := func(message string) ([]plex.Track, int, bool) {
		writeError(w, http.StatusBadRequest, message)
		return nil, 0, false
	}
	var err error
	switch {
	case sources != 1:
		return bad("give one of trackIds, playlistId, artistId, or library with genreId")
	case byIDs:
		if len(req.TrackIDs) == 0 || len(req.TrackIDs) > maxIDs || slices.ContainsFunc(req.TrackIDs, func(id string) bool { return !isID(id) }) {
			return bad("trackIds needs 1 to 1000 numeric ids")
		}
		start = req.Start
		tracks, err = s.plex.Tracks(r.Context(), req.TrackIDs)
	case req.Start < 0:
		return bad("start is outside the list")
	case byPlaylist:
		if !isID(req.PlaylistID) {
			return bad("ids are numbers")
		}
		if _, err = s.plex.Playlist(r.Context(), req.PlaylistID); err == nil {
			tracks, err = pick(r.Context(), func(ctx context.Context, offset, limit int) ([]plex.Track, int, error) {
				return s.plex.PlaylistTracks(ctx, req.PlaylistID, offset, limit)
			}, req.Start, req.Shuffle)
		}
	case byArtist:
		if !isID(req.ArtistID) {
			return bad("ids are numbers")
		}
		var section string
		if section, err = s.plex.ArtistSection(r.Context(), req.ArtistID); err == nil {
			tracks, err = pick(r.Context(), func(ctx context.Context, offset, limit int) ([]plex.Track, int, error) {
				return s.plex.ArtistTracks(ctx, section, req.ArtistID, offset, limit)
			}, req.Start, req.Shuffle)
		}
	default:
		if !isID(req.Library) || !isID(req.GenreID) {
			return bad("library and genreId are needed, both numbers")
		}
		tracks, err = pick(r.Context(), func(ctx context.Context, offset, limit int) ([]plex.Track, int, error) {
			return s.plex.GenreTracks(ctx, req.Library, req.GenreID, offset, limit)
		}, req.Start, req.Shuffle)
	}
	if err != nil {
		fail(w, r, err)
		return nil, 0, false
	}
	return tracks, start, true
}

func (s *server) play(w http.ResponseWriter, r *http.Request) {
	if tracks, start, ok := s.tracks(w, r); ok {
		s.reply(w, r, s.player.Play(tracks, start))
	}
}

func (s *server) enqueue(w http.ResponseWriter, r *http.Request) {
	if tracks, _, ok := s.tracks(w, r); ok {
		s.player.Append(tracks)
		s.reply(w, r, nil)
	}
}

func (s *server) remove(w http.ResponseWriter, r *http.Request) {
	s.reply(w, r, s.player.Remove(r.PathValue("entryId")))
}

func (s *server) clear(w http.ResponseWriter, r *http.Request) {
	s.player.Clear()
	s.reply(w, r, nil)
}

func (s *server) savePlaylist(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title string `json:"title"`
	}
	if !body(w, r, &req) {
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		writeError(w, http.StatusBadRequest, "enter a playlist name")
		return
	}
	queue := s.player.State().Queue
	if len(queue) == 0 {
		writeError(w, http.StatusConflict, "the queue is empty")
		return
	}
	ids := make([]string, len(queue))
	for i, item := range queue {
		ids[i] = item.ID
	}
	s.reply(w, r, s.plex.CreatePlaylist(r.Context(), title, ids))
}

func (s *server) shuffle(w http.ResponseWriter, r *http.Request) {
	s.reply(w, r, s.player.Shuffle())
}

func (s *server) move(w http.ResponseWriter, r *http.Request) {
	var req struct {
		To string `json:"to"`
	}
	if body(w, r, &req) {
		s.reply(w, r, s.player.Move(r.PathValue("entryId"), req.To))
	}
}

func (s *server) control(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
	}
	if body(w, r, &req) {
		s.reply(w, r, s.player.Control(req.Action))
	}
}

func (s *server) jump(w http.ResponseWriter, r *http.Request) {
	var req struct {
		EntryID string `json:"entryId"`
	}
	if body(w, r, &req) {
		s.reply(w, r, s.player.Jump(req.EntryID))
	}
}

func (s *server) seek(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Position *int `json:"position"`
	}
	if !body(w, r, &req) {
		return
	}
	if req.Position == nil {
		writeError(w, http.StatusBadRequest, "position is required")
		return
	}
	s.reply(w, r, s.player.Seek(*req.Position))
}

func (s *server) volume(w http.ResponseWriter, r *http.Request) {
	// A pointer, so a missing field cannot mute the device.
	var req struct {
		Volume *int `json:"volume"`
	}
	if !body(w, r, &req) {
		return
	}
	if req.Volume == nil {
		writeError(w, http.StatusBadRequest, "volume is required")
		return
	}
	s.reply(w, r, s.player.SetVolume(*req.Volume))
}

// stream serves the audio of one queue entry to the renderer.
func (s *server) stream(w http.ResponseWriter, r *http.Request) {
	token, ext, _ := strings.Cut(r.PathValue("file"), ".")
	track, ok := s.player.Lookup(token)
	if !ok || ext != track.Ext {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	// The GET route matches HEAD too, which must not start a download or a transcode.
	if r.Method == http.MethodHead {
		h.Set("Content-Type", track.Mime)
		if track.Transcoded {
			h.Set("Accept-Ranges", "none")
		} else if track.Size > 0 {
			h.Set("Accept-Ranges", "bytes")
			h.Set("Content-Length", strconv.FormatInt(track.Size, 10))
		}
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	started := time.Now()
	slog.Info("audio stream requested", "track", track.ID, "range", r.Header.Get("Range"), "transcoded", track.Transcoded)
	resp, err := s.plex.Stream(ctx, track, r.Header.Get("Range"), r.Header.Get("If-Range"))
	if err != nil {
		if r.Context().Err() == nil {
			slog.Warn("stream failed", "track", track.ID, "error", err)
		}
		http.Error(w, "cannot reach Plex", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusPartialContent, http.StatusRequestedRangeNotSatisfiable:
	default:
		slog.Warn("stream failed", "track", track.ID, "status", resp.StatusCode)
		http.Error(w, "Plex did not deliver the track", http.StatusBadGateway)
		return
	}
	h.Set("Content-Type", track.Mime)
	for _, name := range []string{"Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := resp.Header.Get(name); v != "" {
			h.Set(name, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	bytes, err := copyAudio(ctx, w, resp, track.ID, !track.Transcoded, func(ctx context.Context, rangeHeader, ifRange string) (*http.Response, error) {
		return s.plex.Stream(ctx, track, rangeHeader, ifRange)
	})
	slog.Info("audio stream finished", "track", track.ID, "status", resp.StatusCode, "bytes", bytes, "expected_bytes", resp.ContentLength, "elapsed", time.Since(started), "canceled", r.Context().Err() != nil)
	if err != nil {
		slog.Warn("audio stream interrupted", "track", track.ID, "bytes", bytes, "error", err, "canceled", r.Context().Err() != nil)
		// Break the connection, or a cut transcode looks like a complete track.
		panic(http.ErrAbortHandler)
	}
}

func art(open func(ctx context.Context, id string) (*http.Response, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		resp, err := open(r.Context(), id)
		if err != nil {
			fail(w, r, err)
			return
		}
		relayImage(w, resp)
	}
}

func relayImage(w http.ResponseWriter, resp *http.Response) {
	defer resp.Body.Close()
	kind := resp.Header.Get("Content-Type")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(kind, "image/") {
		writeError(w, http.StatusNotFound, "no cover")
		return
	}
	h := w.Header()
	h.Set("Content-Type", kind)
	h.Set("Cache-Control", "private, max-age=86400")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox") // an SVG must not run scripts on this origin
	if n := resp.Header.Get("Content-Length"); n != "" {
		h.Set("Content-Length", n)
	}
	io.Copy(w, resp.Body)
}

func (s *server) repeat(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if !body(w, r, &req) {
		return
	}
	if req.Enabled == nil {
		writeError(w, http.StatusBadRequest, "enabled is required")
		return
	}
	s.player.SetRepeat(*req.Enabled)
	s.reply(w, r, nil)
}
