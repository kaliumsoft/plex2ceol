package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"plex2ceol/internal/player"
	"plex2ceol/internal/plex"
	"plex2ceol/internal/renderer"
	"plex2ceol/internal/renderer/renderertest"
	"plex2ceol/internal/store"
)

const (
	token = "s3cret-token"
	audio = "0123456789"
)

type fakePlex struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string // method and URL
	query    map[string]string
}

func (f *fakePlex) count(substring string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.requests {
		if strings.Contains(r, substring) {
			n++
		}
	}
	return n
}

var items = map[string]string{
	"1":  `{"ratingKey":"1","type":"track","title":"One","parentTitle":"Album","parentRatingKey":"10","grandparentTitle":"Band","index":1,"duration":200000,"thumb":"/thumb/10","Media":[{"container":"flac","audioCodec":"flac","audioChannels":2,"Part":[{"key":"/library/parts/1/file.flac","size":10,"Stream":[{"streamType":2,"bitDepth":24,"samplingRate":96000}]}]}]}`,
	"2":  `{"ratingKey":"2","type":"track","title":"Two","duration":100000,"Media":[{"container":"mp4","audioCodec":"alac","audioChannels":2,"Part":[{"key":"/library/parts/2/file.m4a","size":99}]}]}`,
	"10": `{"ratingKey":"10","type":"album","title":"Album","parentTitle":"Band","year":1999,"thumb":"/thumb/10"}`,
	"11": `{"ratingKey":"11","type":"album","title":"Bare"}`,
	"12": `{"ratingKey":"12","type":"album","title":"Odd","thumb":"/thumb/html"}`,
	"13": `{"ratingKey":"13","type":"album","title":"Elsewhere","thumb":"http://evil.example/cover.jpg"}`,
	"14": `{"ratingKey":"14","type":"album","title":"Single","parentTitle":"Band","year":2001}`,
	"20": `{"ratingKey":"20","type":"artist","title":"Band","librarySectionID":3}`,
}

var playlists = map[string]string{
	"30": `{"ratingKey":"30","type":"playlist","playlistType":"audio","title":"Long","smart":false,"composite":"/thumb/10"}`,
	"31": `{"ratingKey":"31","type":"playlist","playlistType":"audio","title":"Empty","smart":true,"leafCount":102}`,
	"32": `{"ratingKey":"32","type":"playlist","playlistType":"video","title":"Films","composite":"/thumb/10"}`,
	"33": `{"ratingKey":"33","type":"playlist","playlistType":"audio","title":"Far","composite":"http://evil.example/c.jpg"}`,
}

// page answers a paged listing of total tracks numbered from base.
func page(w http.ResponseWriter, r *http.Request, base, total int) {
	start, _ := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Start"))
	size, _ := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Size"))
	list := []string{}
	for i := start; i < min(start+size, total); i++ {
		list = append(list, fmt.Sprintf(`{"ratingKey":"%d","type":"track","title":"T","Media":[{"container":"flac","audioCodec":"flac","Part":[{"key":"/library/parts/x","size":1}]}]}`, base+i))
	}
	fmt.Fprintf(w, `{"MediaContainer":{"totalSize":%d,"Metadata":[%s]}}`, total, strings.Join(list, ","))
}

func newFakePlex(t *testing.T) *fakePlex {
	f := &fakePlex{}
	send := func(w http.ResponseWriter, list ...string) {
		io.WriteString(w, `{"MediaContainer":{"totalSize":42,"Metadata":[`+strings.Join(list, ",")+`]}}`)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/library/sections", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"MediaContainer":{"Directory":[{"key":"3","type":"artist","title":"Music"},{"key":"4","type":"movie","title":"Films"}]}}`)
	})
	mux.HandleFunc("/library/sections/3/all", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case q.Get("type") == "8":
			send(w, items["20"])
		case q.Get("type") == "10" && q.Has("artist.id"):
			if q.Get("artist.id") != "20" || q.Get("sort") != "album.year:desc,album.titleSort,track.absoluteIndex" {
				t.Errorf("artist tracks query: %s", r.URL.RawQuery)
			}
			page(w, r, 7000, 1200)
		case q.Get("type") == "10": // genre 5 has tracks, the others none
			page(w, r, 5000, map[string]int{"5": 1500}[q.Get("album.genre")])
		case q.Has("artist.id"):
			if q.Get("artist.id") != "20" || q.Get("sort") != "year:desc,titleSort" || q.Get("type") != "9" {
				t.Errorf("artist albums query: %s", r.URL.RawQuery)
			}
			send(w, items["14"], items["10"])
		default:
			send(w, items["10"])
		}
	})
	mux.HandleFunc("/library/sections/3/genre", func(w http.ResponseWriter, r *http.Request) {
		list := `{"key":"5","title":"Rock"},{"key":"7","title":"jazz"}`
		if r.URL.Query().Get("type") == "8" {
			list = `{"key":"5","title":"Rock"},{"key":"9","title":"Ambient"}`
		}
		io.WriteString(w, `{"MediaContainer":{"Directory":[`+list+`]}}`)
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"MediaContainer":{"machineIdentifier":"test-server"}}`)
	})
	mux.HandleFunc("POST /playlists", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("type") != "audio" || q.Get("smart") != "0" || q.Get("title") != "A & B" ||
			q.Get("uri") != "server://test-server/com.plexapp.plugins.library/library/metadata/2,1,2" {
			t.Errorf("create playlist: %s", r.URL.RawQuery)
		}
		send(w, playlists["30"])
	})
	mux.HandleFunc("/playlists", func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Get("playlistType") != "audio" || q.Get("sectionID") != "3" {
			t.Errorf("playlists query: %s", r.URL.RawQuery)
		}
		send(w, playlists["30"], playlists["31"])
	})
	mux.HandleFunc("/playlists/{id}", func(w http.ResponseWriter, r *http.Request) {
		if p, ok := playlists[r.PathValue("id")]; ok {
			send(w, p)
		} else {
			http.NotFound(w, r)
		}
	})
	mux.HandleFunc("/playlists/{id}/items", func(w http.ResponseWriter, r *http.Request) {
		page(w, r, 1000, map[string]int{"30": 2500}[r.PathValue("id")])
	})
	mux.HandleFunc("/library/metadata/{ids}", func(w http.ResponseWriter, r *http.Request) {
		var found []string
		for _, id := range strings.Split(r.PathValue("ids"), ",") {
			if item, ok := items[id]; ok {
				found = append(found, item)
			}
		}
		if found == nil {
			http.NotFound(w, r)
			return
		}
		send(w, found...)
	})
	mux.HandleFunc("/library/metadata/{id}/children", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") == "20" {
			send(w) // as Plex does for an artist with only singles or live albums
		} else {
			send(w, items["1"], items["2"])
		}
	})
	mux.HandleFunc("/hubs/search", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"MediaContainer":{"Hub":[{"type":"track","Metadata":[`+items["1"]+`,{"ratingKey":"9","type":"track","librarySectionID":99}]}]}}`)
	})
	mux.HandleFunc("/library/parts/1/file.flac", func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "", time.Unix(1000, 0), strings.NewReader(audio))
	})
	mux.HandleFunc("/music/:/transcode/universal/start.mp3", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.query = map[string]string{}
		for k := range r.URL.Query() {
			f.query[k] = r.URL.Query().Get(k)
		}
		f.mu.Unlock()
		w.(http.Flusher).Flush() // chunked, as a live transcode is
		io.WriteString(w, "transcoded")
	})
	mux.HandleFunc("/photo/:/transcode", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("width") != "480" || q.Get("height") != "480" || q.Get("minSize") != "1" || q.Get("upscale") != "0" {
			t.Errorf("photo transcode parameters: %s", r.URL.RawQuery)
		}
		switch q.Get("url") {
		case "/thumb/10":
			w.Header().Set("Content-Type", "image/jpeg")
			io.WriteString(w, "jpeg")
		case "/thumb/html":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<script>")
		default:
			http.NotFound(w, r)
		}
	})
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != token || strings.Contains(r.URL.String(), token) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.String())
		f.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

type app struct {
	t        *testing.T
	url      string
	plex     *fakePlex
	ceol     *renderertest.Fake
	shutdown func() // as main does it; also run at cleanup
}

func newApp(t *testing.T) *app {
	return newAppAt(t, filepath.Join(t.TempDir(), "app.db"))
}

func newAppAt(t *testing.T, dbPath string) *app {
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	px, ceol := newFakePlex(t), renderertest.New(t)
	client := plex.New(px.URL, token)
	pl := player.New(player.Options{
		Find:      func(ctx context.Context) (*renderer.Device, error) { return renderer.Connect(ctx, ceol.Host()) },
		PublicURL: "http://app", Listen: ":6060", Store: db,
		Intervals: player.Intervals{Active: 2 * time.Millisecond, Idle: 2 * time.Millisecond, Retry: 2 * time.Millisecond,
			Grace: time.Minute, Start: time.Minute, Stale: time.Minute},
	})
	if err := pl.Restore(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { pl.Run(ctx); close(done) }()
	srv := httptest.NewServer(New(client, pl, fstest.MapFS{"index.html": {Data: []byte("ui")}}))
	shutdown := sync.OnceFunc(func() {
		srv.Close()
		cancel()
		<-done
		pl.Flush()
		db.Close()
	})
	t.Cleanup(shutdown)
	a := &app{t, srv.URL, px, ceol, shutdown}
	for deadline := time.Now().Add(10 * time.Second); !pl.State().Renderer.Online; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("renderer not found")
		}
	}
	return a
}

func (a *app) do(method, path, body string, header ...string) (*http.Response, string) {
	a.t.Helper()
	req, err := http.NewRequest(method, a.url+path, strings.NewReader(body))
	if err != nil {
		a.t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		a.t.Fatal(err)
	}
	if strings.Contains(string(b), token) {
		a.t.Fatalf("%s %s leaks the Plex token: %s", method, path, b)
	}
	return resp, string(b)
}

// queue plays tracks 1 and 2 and returns their stream paths.
func (a *app) queue() (string, string) {
	a.t.Helper()
	paths := []string{}
	for _, start := range []string{"1", "0"} {
		if start == "1" {
			a.do("POST", "/api/play", `{"trackIds":["1","2"],"start":1}`)
		} else {
			state := a.state()
			a.do("POST", "/api/jump", `{"entryId":"`+state.Queue[0].EntryID+`"}`)
		}
		want := map[string]string{"1": ".mp3", "0": ".flac"}[start]
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
			if uri := a.ceol.Get().URI; strings.HasSuffix(uri, want) {
				paths = append(paths, strings.TrimPrefix(uri, "http://app"))
				break
			}
			if time.Now().After(deadline) {
				a.t.Fatal("no URI on the renderer")
			}
		}
	}
	return paths[1], paths[0]
}

func (a *app) state() (s struct {
	Queue []struct{ EntryID, Format string }
	Plex  struct{ Online bool }
}) {
	_, body := a.do("GET", "/api/state", "")
	if err := json.Unmarshal([]byte(body), &s); err != nil {
		a.t.Fatal(err)
	}
	return s
}

func TestBrowse(t *testing.T) {
	a := newApp(t)
	for path, want := range map[string]string{
		"/api/libraries":                               `[{"id":"3","title":"Music"}]`,
		"/api/libraries/3/artists":                     `{"items":[{"id":"20","title":"Band"}],"total":42}`,
		"/api/libraries/3/albums?limit=5":              `{"items":[{"id":"10","title":"Album","artist":"Band","year":1999}],"total":42}`,
		"/api/artists/20/albums":                       `{"artist":{"id":"20","title":"Band"},"items":[{"id":"14","title":"Single","artist":"Band","year":2001},{"id":"10",`,
		"/api/libraries/3/playlists":                   `{"items":[{"id":"30","title":"Long","smart":false},{"id":"31","title":"Empty","smart":true}]}`,
		"/api/playlists/30/tracks?offset=2498&limit=5": `"playlist":{"id":"30","title":"Long","smart":false},"total":2500}`,
		"/api/playlists/31/tracks":                     `{"items":[],"playlist":{"id":"31","title":"Empty","smart":true},"total":0}`,
		"/api/libraries/3/genres":                      `{"items":[{"id":"9","title":"Ambient"},{"id":"7","title":"jazz"},{"id":"5","title":"Rock"}]}`,
		"/api/libraries/3/albums?genre=5":              `{"items":[{"id":"10",`,
		"/api/albums/10/tracks":                        `"format":"FLAC 24/96","transcoded":false}`,
		"/api/search?library=3&q=o":                    `{"artists":[],"albums":[],"tracks":[{"id":"1","title":"One","artist":"Band","album":"Album","albumId":"10","disc":0,"number":1,"duration":200,"format":"FLAC 24/96","transcoded":false}]}`,
		"/api/search?library=3&q=":                     `{"artists":[],"albums":[],"tracks":[]}`,
		"/api/state":                                   `"queue":[]`,
		"/healthz":                                     "",
		"/":                                            "ui",
	} {
		resp, body := a.do("GET", path, "")
		if resp.StatusCode != 200 || !strings.Contains(body, want) {
			t.Errorf("%s: %d %s", path, resp.StatusCode, body)
		}
	}
}

func TestBadRequests(t *testing.T) {
	a := newApp(t)
	tooMany := `{"trackIds":[` + strings.Repeat(`"1",`, 1000) + `"1"]}`
	tests := []struct {
		method, path, body string
		status             int
	}{
		{"GET", "/api/albums/abc/tracks", "", 400},
		{"GET", "/api/albums/99/tracks", "", 404},
		{"GET", "/api/albums/20/tracks", "", 404},
		{"GET", "/api/libraries/3/albums?limit=0", "", 400},
		{"GET", "/api/search?q=x", "", 400},
		{"POST", "/api/play", `{"trackIds":["../1"]}`, 400},
		{"POST", "/api/play", `{"trackIds":[]}`, 400},
		{"POST", "/api/play", `{"trackIds":["1"],"start":1}`, 400},
		{"POST", "/api/play", `{"trackIds":["99"]}`, 404},
		{"POST", "/api/queue/playlist", `{"title":" "}`, 400},
		{"POST", "/api/queue/playlist", `{"title":"Empty"}`, 409},
		{"POST", "/api/queue", tooMany, 400},
		{"POST", "/api/queue", `{"trackIds":["` + strings.Repeat("1", maxBody) + `"]}`, 400},
		{"POST", "/api/volume", `{}`, 400},
		{"POST", "/api/volume", `{"volume":101}`, 400},
		{"POST", "/api/seek", `{"position":1}`, 409},
		{"POST", "/api/control", `{"action":"eject"}`, 400},
		{"POST", "/api/control", `{"action":"play"}`, 409},
		{"DELETE", "/api/queue/77", "", 404},
		{"GET", "/art/abc", "", 400},
		{"GET", "/api/libraries/3/albums?genre=rock", "", 400},
		{"GET", "/api/playlists/32/tracks", "", 404},
		{"GET", "/api/playlists/99/tracks", "", 404},
		{"POST", "/api/play", `{}`, 400},
		{"POST", "/api/play", `{"trackIds":["1"],"playlistId":"30"}`, 400},
		{"POST", "/api/play", `{"trackIds":[],"library":"3","genreId":"5"}`, 400},
		{"POST", "/api/queue", `{"playlistId":"30","library":"3","genreId":"5"}`, 400},
		{"POST", "/api/play", `{"genreId":"5"}`, 400},
		{"POST", "/api/play", `{"library":"3"}`, 400},
		{"POST", "/api/play", `{"playlistId":"../30"}`, 400},
		{"POST", "/api/play", `{"playlistId":"30","start":-1}`, 400},
		{"POST", "/api/play", `{"playlistId":"30","start":2500}`, 400},
		{"POST", "/api/play", `{"playlistId":"31"}`, 409},
		{"POST", "/api/queue", `{"playlistId":"31","shuffle":true}`, 409},
		{"POST", "/api/play", `{"library":"3","genreId":"6","shuffle":true}`, 409},
		{"POST", "/api/play", `{"playlistId":"32"}`, 404},
		{"POST", "/api/play", `{"playlistId":"99"}`, 404},
		{"POST", "/api/play", `{"artistId":"10"}`, 404},
		{"POST", "/api/queue", `{"artistId":"99","shuffle":true}`, 404},
		{"POST", "/api/play", `{"artistId":"../20"}`, 400},
		{"POST", "/api/play", `{"artistId":"20","start":-1}`, 400},
		{"POST", "/api/play", `{"artistId":"20","start":1200}`, 400},
		{"POST", "/api/play", `{"artistId":"20","playlistId":"30"}`, 400},
		{"POST", "/api/play", `{"artistId":"20","trackIds":["1"]}`, 400},
		{"POST", "/api/queue", `{"artistId":"20","library":"3","genreId":"5"}`, 400},
		{"GET", "/stream/nope.flac", "", 404},
		{"HEAD", "/stream/nope.flac", "", 404},
	}
	for _, tt := range tests {
		resp, body := a.do(tt.method, tt.path, tt.body)
		if resp.StatusCode != tt.status || strings.HasPrefix(tt.path, "/api/") && !strings.Contains(body, `"error":`) {
			t.Errorf("%s %s: %d %s", tt.method, tt.path, resp.StatusCode, body)
		}
	}
	resp, _ := a.do("POST", "/api/volume", `{"volume":90}`, "Sec-Fetch-Site", "cross-site")
	if resp.StatusCode != 403 || a.ceol.Count("SetVolume") != 0 {
		t.Errorf("cross-site request: %d", resp.StatusCode)
	}
}

func TestPlexDown(t *testing.T) {
	a := newApp(t)
	a.plex.Close()
	resp, body := a.do("GET", "/api/libraries", "")
	if resp.StatusCode != 502 || !strings.Contains(body, "cannot reach Plex") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if a.state().Plex.Online {
		t.Fatal("Plex shown online")
	}
}

func TestStream(t *testing.T) {
	a := newApp(t)
	flac, mp3 := a.queue()
	if _, body := a.do("GET", "/api/state", ""); strings.Contains(body, "library/parts") ||
		strings.Contains(body, strings.TrimSuffix(strings.TrimPrefix(flac, "/stream/"), ".flac")) {
		t.Fatalf("state exposes internals: %s", body)
	}

	for _, path := range []string{flac, mp3} {
		resp, body := a.do("HEAD", path, "")
		if resp.StatusCode != 200 || body != "" {
			t.Fatalf("HEAD %s: %d", path, resp.StatusCode)
		}
		if path == flac && (resp.ContentLength != 10 || resp.Header.Get("Content-Type") != "audio/flac" || resp.Header.Get("Accept-Ranges") != "bytes") {
			t.Fatalf("HEAD headers %v", resp.Header)
		}
		if path == mp3 && (resp.ContentLength != -1 || resp.Header.Get("Content-Type") != "audio/mpeg") {
			t.Fatalf("HEAD headers %v %d", resp.Header, resp.ContentLength)
		}
	}
	if n := a.plex.count("/library/parts") + a.plex.count("transcode"); n != 0 {
		t.Fatalf("HEAD caused %d upstream requests", n)
	}

	for _, tt := range []struct {
		header       []string
		status       int
		body, crange string
	}{
		{nil, 200, audio, ""},
		{[]string{"Range", "bytes=2-4"}, 206, "234", "bytes 2-4/10"},
		{[]string{"Range", "bytes=20-"}, 416, "", "bytes */10"},
		{[]string{"Range", "bytes=2-4", "If-Range", "Mon, 02 Jan 2006 15:04:05 GMT"}, 200, audio, ""},
	} {
		resp, body := a.do("GET", flac, "", tt.header...)
		if resp.StatusCode != tt.status || resp.Header.Get("Content-Range") != tt.crange ||
			tt.status != 416 && (body != tt.body || resp.ContentLength != int64(len(tt.body)) || resp.Header.Get("Content-Type") != "audio/flac") {
			t.Errorf("%v: %d %q %v", tt.header, resp.StatusCode, body, resp.Header)
		}
	}

	resp, body := a.do("GET", mp3, "")
	a.plex.mu.Lock()
	q := a.plex.query
	a.plex.mu.Unlock()
	if resp.StatusCode != 200 || body != "transcoded" || q["path"] != "/library/metadata/2" || q["musicBitrate"] != "320" ||
		q["directPlay"] != "0" || q["session"] == "" {
		t.Fatalf("transcode: %d %q %v", resp.StatusCode, body, q)
	}
	// The extension is part of the address.
	if resp, _ := a.do("GET", strings.TrimSuffix(flac, ".flac")+".mp3", ""); resp.StatusCode != 404 {
		t.Fatalf("wrong extension: %d", resp.StatusCode)
	}
	a.do("DELETE", "/api/queue", "")
	if resp, _ := a.do("GET", flac, ""); resp.StatusCode != 404 {
		t.Fatalf("token survived clear: %d", resp.StatusCode)
	}
}

func TestArt(t *testing.T) {
	a := newApp(t)
	resp, body := a.do("GET", "/art/10", "")
	if resp.StatusCode != 200 || body != "jpeg" || resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Cache-Control") == "" {
		t.Fatalf("%d %q %v", resp.StatusCode, body, resp.Header)
	}
	for _, id := range []string{"11", "12", "99"} {
		if resp, body := a.do("GET", "/art/"+id, ""); resp.StatusCode != 404 || strings.Contains(body, "script") {
			t.Errorf("art %s: %d %s", id, resp.StatusCode, body)
		}
	}
	// A thumb that is an absolute URL must not reach the transcoder.
	before := a.plex.count("/photo/")
	if resp, body := a.do("GET", "/art/13", ""); resp.StatusCode != 404 || a.plex.count("/photo/") != before || before == 0 {
		t.Errorf("absolute thumb: %d %s, transcoder requests %d then %d", resp.StatusCode, body, before, a.plex.count("/photo/"))
	}
}

type queueState struct {
	Index    int
	QueueRev int64
	Queue    []struct {
		ID, EntryID string
		Played      bool
	}
}

func (a *app) call(method, path, body string) (queueState, string) {
	a.t.Helper()
	resp, text := a.do(method, path, body)
	var s queueState
	if err := json.Unmarshal([]byte(text), &s); err != nil || resp.StatusCode != 200 {
		a.t.Fatalf("%s %s: %d %.200s", method, path, resp.StatusCode, text)
	}
	return s, text
}

// shuffled verifies a random pick of ids in [base, base+total).
func shuffled(t *testing.T, s queueState, base, total int) {
	t.Helper()
	seen, beyond, ordered := map[int]bool{}, 0, true
	for i, track := range s.Queue {
		id, err := strconv.Atoi(track.ID)
		if err != nil || id < base || id >= base+total || seen[id] {
			t.Fatalf("unexpected or repeated id %s", track.ID)
		}
		seen[id] = true
		if id >= base+maxIDs {
			beyond++
		}
		ordered = ordered && id == base+i
	}
	if len(s.Queue) != maxIDs || beyond == 0 || ordered || s.Index != 0 {
		t.Fatalf("%d tracks, %d from beyond the first page, in order %v, index %d", len(s.Queue), beyond, ordered, s.Index)
	}
}

func TestPlayPlaylistAndGenre(t *testing.T) {
	a := newApp(t)
	// check verifies size, first and last id of the queue.
	check := func(s queueState, size, first, last int) {
		t.Helper()
		if len(s.Queue) != size || s.Queue[0].ID != strconv.Itoa(first) || s.Queue[size-1].ID != strconv.Itoa(last) {
			t.Fatalf("%d tracks from %s to %s", len(s.Queue), s.Queue[0].ID, s.Queue[len(s.Queue)-1].ID)
		}
	}
	s, _ := a.call("POST", "/api/play", `{"playlistId":"30","start":2000}`)
	check(s, 500, 3000, 3499)
	if s.Index != 0 {
		t.Fatalf("index %d", s.Index)
	}
	s, _ = a.call("POST", "/api/play", `{"playlistId":"30","start":1200}`)
	check(s, 1000, 2200, 3199)

	before := a.plex.count("/playlists/30/items")
	s, _ = a.call("POST", "/api/play", `{"playlistId":"30","shuffle":true}`)
	shuffled(t, s, 1000, 2500)
	if n := a.plex.count("/playlists/30/items") - before; n != 3 {
		t.Fatalf("%d pages for 2500 tracks", n)
	}

	s, _ = a.call("POST", "/api/play", `{"library":"3","genreId":"5"}`)
	check(s, 1000, 5000, 5999)
	s, _ = a.call("POST", "/api/play", `{"library":"3","genreId":"5","shuffle":true}`)
	shuffled(t, s, 5000, 1500)
	if a.plex.count("type=10&push=1&album.genre=5&or=1&artist.genre=5&pop=1&") == 0 {
		t.Fatal("genre tracks not asked with the ordered OR filter")
	}

	s, _ = a.call("POST", "/api/queue", `{"playlistId":"30","start":2498}`)
	if len(s.Queue) != 1002 || s.Queue[1001].ID != "3499" {
		t.Fatalf("%d tracks after append", len(s.Queue))
	}
}

func TestPlayArtist(t *testing.T) {
	a := newApp(t)
	check := func(s queueState, size, first, last int) {
		t.Helper()
		if len(s.Queue) != size || s.Queue[0].ID != strconv.Itoa(first) || s.Queue[size-1].ID != strconv.Itoa(last) || s.Index != 0 {
			t.Fatalf("%d tracks from %s to %s, index %d", len(s.Queue), s.Queue[0].ID, s.Queue[len(s.Queue)-1].ID, s.Index)
		}
	}

	s, _ := a.call("POST", "/api/play", `{"artistId":"20"}`)
	check(s, 1000, 7000, 7999)
	s, _ = a.call("POST", "/api/play", `{"artistId":"20","start":1100}`)
	check(s, 100, 8100, 8199)

	lookups, pages := a.plex.count("/library/metadata/20"), a.plex.count("artist.id=20")
	s, _ = a.call("POST", "/api/play", `{"artistId":"20","shuffle":true}`)
	shuffled(t, s, 7000, 1200)
	if l, p := a.plex.count("/library/metadata/20")-lookups, a.plex.count("artist.id=20")-pages; l != 1 || p != 2 {
		t.Fatalf("%d artist lookups, %d pages for 1200 tracks", l, p)
	}

	s, _ = a.call("POST", "/api/queue", `{"artistId":"20","start":1198}`)
	if len(s.Queue) != 1002 || s.Queue[1000].ID != "8198" || s.Queue[1001].ID != "8199" {
		t.Fatalf("%d tracks after append", len(s.Queue))
	}
}

func TestGenreAlbumsQueryOrder(t *testing.T) {
	a := newApp(t)
	a.do("GET", "/api/libraries/3/albums?genre=5&offset=10&limit=20", "")
	const want = "/all?type=9&push=1&album.genre=5&or=1&artist.genre=5&pop=1&sort=titleSort&X-Plex-Container-Start=10&X-Plex-Container-Size=20"
	if a.plex.count(want) != 1 {
		t.Fatalf("requests %v", a.plex.requests)
	}
}

func TestSaveQueueAsPlaylist(t *testing.T) {
	a := newApp(t)
	before, _ := a.call("POST", "/api/queue", `{"trackIds":["2","1","2"]}`)
	after, _ := a.call("POST", "/api/queue/playlist", `{"title":" A & B "}`)
	if a.plex.count("POST /playlists?") != 1 || after.QueueRev != before.QueueRev {
		t.Fatal("expected one new playlist and the original queue")
	}
}

func TestQueueRevision(t *testing.T) {
	a := newApp(t)
	rev := func(s queueState) string { return strconv.FormatInt(s.QueueRev, 10) }
	s, _ := a.call("GET", "/api/state", "")
	if s.QueueRev <= 0 || s.QueueRev >= 1<<53 {
		t.Fatalf("revision %d", s.QueueRev)
	}
	last := s.QueueRev
	// changed verifies the revision moved and the reply has the whole queue.
	changed := func(method, path, body string, size int) queueState {
		t.Helper()
		s, _ := a.call(method, path+"?rev="+strconv.FormatInt(last, 10), body)
		if s.QueueRev == last || s.Queue == nil || len(s.Queue) != size {
			t.Fatalf("%s %s: revision %d after %d, %d tracks", method, path, s.QueueRev, last, len(s.Queue))
		}
		last = s.QueueRev
		return s
	}
	changed("POST", "/api/play", `{"trackIds":["1","2"]}`, 2)
	s = changed("POST", "/api/queue", `{"trackIds":["1"]}`, 3)

	for _, query := range []string{"?rev=" + rev(s), "?rev=" + strconv.FormatInt(s.QueueRev+1, 10), "?rev=x", ""} {
		got, text := a.call("GET", "/api/state"+query, "")
		if query == "?rev="+rev(s) {
			if !strings.Contains(text, `"queue":null`) || got.QueueRev != s.QueueRev {
				t.Fatalf("matching revision: %s", text)
			}
		} else if len(got.Queue) != 3 {
			t.Fatalf("%q: %d tracks", query, len(got.Queue))
		}
	}

	next, _ := a.call("POST", "/api/control?rev="+rev(s), `{"action":"next"}`)
	if next.QueueRev != last || len(next.Queue) != 3 || next.Index != 1 {
		t.Fatalf("next: revision %d, %d tracks, index %d", next.QueueRev, len(next.Queue), next.Index)
	}
	changed("DELETE", "/api/queue/"+s.Queue[2].EntryID, "", 2)
	s, text := a.call("DELETE", "/api/queue", "")
	if s.QueueRev == last || !strings.Contains(text, `"queue":[]`) {
		t.Fatalf("clear: %s", text)
	}
	if other := player.New(player.Options{}).State().QueueRev; other == player.New(player.Options{}).State().QueueRev {
		t.Fatal("revisions do not differ between starts")
	}
}

func TestPlaylistArt(t *testing.T) {
	a := newApp(t)
	resp, body := a.do("GET", "/art/playlist/30", "")
	if resp.StatusCode != 200 || body != "jpeg" || resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		resp.Header.Get("Cache-Control") == "" || resp.Header.Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("%d %q %v", resp.StatusCode, body, resp.Header)
	}
	before := a.plex.count("/photo/")
	// Without a composite, not audio, an absolute URL, unknown.
	for _, id := range []string{"31", "32", "33", "99"} {
		if resp, body := a.do("GET", "/art/playlist/"+id, ""); resp.StatusCode != 404 {
			t.Errorf("art of playlist %s: %d %s", id, resp.StatusCode, body)
		}
	}
	if a.plex.count("/photo/") != before {
		t.Error("asked the transcoder for a playlist without a usable composite")
	}
}

func TestNoLogWhenTheBrowserLeaves(t *testing.T) {
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(old)
	px := newFakePlex(t)
	h := New(plex.New(px.URL, token), nil, fstest.MapFS{})
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/art/10", nil).WithContext(gone))
	if log.Len() != 0 {
		t.Fatalf("logged: %s", log.String())
	}
	px.Close()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/art/10", nil))
	if !strings.Contains(log.String(), "Plex request failed") {
		t.Fatalf("a real failure is not logged: %q", log.String())
	}
}

type historyPage struct {
	Items []struct {
		ID, Title, Format, PlayID, PlayedAt string
	}
	Total int
}

// history waits until there are total plays.
func (a *app) history(query string, total int) (historyPage, string) {
	a.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		resp, body := a.do("GET", "/api/history"+query, "")
		var h historyPage
		if err := json.Unmarshal([]byte(body), &h); err != nil || resp.StatusCode != 200 {
			a.t.Fatalf("%d %s", resp.StatusCode, body)
		}
		if h.Total == total {
			return h, body
		}
		if time.Now().After(deadline) {
			a.t.Fatalf("history total %d, want %d", h.Total, total)
		}
	}
}

// streamPath is the path of the URI the renderer was last given.
func (a *app) streamPath() string { return strings.TrimPrefix(a.ceol.Get().URI, "http://app") }

func TestHistoryAPI(t *testing.T) {
	a := newApp(t)
	if _, body := a.history("", 0); strings.TrimSpace(body) != `{"items":[],"total":0}` {
		t.Fatal(body)
	}
	a.call("POST", "/api/play", `{"trackIds":["1","2"]}`)
	a.history("", 1)
	a.call("POST", "/api/control", `{"action":"next"}`)
	h, body := a.history("", 2)
	first, second := h.Items[0], h.Items[1]
	if first.ID != "2" || second.ID != "1" || first.PlayID == second.PlayID || first.PlayID == "" || second.Format != "FLAC 24/96" {
		t.Fatal(body)
	}
	if at, err := time.Parse(time.RFC3339, first.PlayedAt); err != nil || !strings.HasSuffix(first.PlayedAt, "Z") || time.Since(at) > time.Minute {
		t.Fatalf("playedAt %q", first.PlayedAt)
	}
	_, state := a.do("GET", "/api/state", "")
	stream := strings.TrimSuffix(strings.TrimPrefix(a.streamPath(), "/stream/"), ".mp3")
	for _, secret := range []string{"library/parts", "artKey", "partKey", "PartKey", "mime", "Ext", stream} {
		if strings.Contains(body+state, secret) {
			t.Errorf("the API shows %q: %s %s", secret, body, state)
		}
	}
	if page, body := a.history("?offset=1&limit=1", 2); len(page.Items) != 1 || page.Items[0].ID != "1" {
		t.Fatal(body)
	}
	if resp, _ := a.do("GET", "/api/history?limit=0", ""); resp.StatusCode != 400 {
		t.Fatalf("limit 0: %d", resp.StatusCode)
	}
}

func TestShuffleAndMove(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")
	a := newAppAt(t, path)
	ids := func(s queueState) (out string) {
		for _, track := range s.Queue {
			out += track.ID
		}
		return out
	}
	// status sends a request that is to be refused.
	status := func(path, body string, want int) {
		t.Helper()
		if resp, text := a.do("POST", path, body); resp.StatusCode != want || !strings.Contains(text, `"error":"`) {
			t.Fatalf("%s %s: %d %.200s", path, body, resp.StatusCode, text)
		}
	}
	status("/api/queue/shuffle", "", 409)

	s, _ := a.call("POST", "/api/queue", `{"trackIds":["1","2","1","2","2"]}`)
	first := s.Queue[0].EntryID
	s, _ = a.call("POST", "/api/queue/"+first+"/move", `{"to":"bottom"}`)
	if ids(s) != "21221" || s.Queue[4].EntryID != first || s.Index != -1 {
		t.Fatalf("after move %s, %+v", ids(s), s)
	}
	status("/api/queue/999/move", `{"to":"up"}`, 404)
	status("/api/queue/"+first+"/move", `{"to":"left"}`, 400)
	status("/api/queue/"+first+"/move", `not json`, 400)

	s, _ = a.call("POST", "/api/queue/shuffle", "")
	want := ids(s)
	a.shutdown()

	after := newAppAt(t, path)
	restored, _ := after.call("GET", "/api/state", "")
	if ids(restored) != want || restored.Index != -1 {
		t.Fatalf("restored %s, index %d, want %s", ids(restored), restored.Index, want)
	}
}

func TestRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")
	before := newAppAt(t, path)
	before.call("POST", "/api/play", `{"trackIds":["1","2","1"]}`)
	before.history("", 1)
	oldStream := before.streamPath()
	before.shutdown()

	var disk []byte
	for _, name := range []string{path, path + "-wal"} {
		b, _ := os.ReadFile(name)
		disk = append(disk, b...)
	}
	stream := strings.TrimSuffix(strings.TrimPrefix(oldStream, "/stream/"), ".flac")
	if !bytes.Contains(disk, []byte("/library/parts/1/file.flac")) || bytes.Contains(disk, []byte(stream)) || bytes.Contains(disk, []byte(token)) {
		t.Fatal("the database lacks the part key or holds a token")
	}

	// Plex being down does not matter for the restore.
	down := newAppAt(t, path)
	down.plex.Close()
	s, _ := down.call("GET", "/api/state", "")
	if len(s.Queue) != 3 || s.Index != 0 || !s.Queue[0].Played || s.Queue[1].Played {
		t.Fatalf("restored %+v", s)
	}
	down.shutdown()

	after := newAppAt(t, path)
	after.history("", 1)
	if calls := after.ceol.Get().Calls; len(calls) != 0 {
		t.Fatalf("restore sent %v", calls)
	}
	after.call("POST", "/api/control", `{"action":"play"}`)
	after.history("", 2)
	newStream := after.streamPath()
	if resp, body := after.do("GET", newStream, ""); resp.StatusCode != 200 || body != audio || newStream == oldStream {
		t.Fatalf("stream %s: %d %q", newStream, resp.StatusCode, body)
	}
	if resp, _ := after.do("GET", oldStream, ""); resp.StatusCode != 404 {
		t.Fatalf("old token: %d", resp.StatusCode)
	}
}
