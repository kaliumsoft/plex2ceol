package plex

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

type Library struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type Artist struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type Album struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Artist string `json:"artist"`
	Year   int    `json:"year"`
}

type Playlist struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Smart bool   `json:"smart"`
}

type Genre struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type Track struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Artist     string `json:"artist"`
	Album      string `json:"album"`
	AlbumID    string `json:"albumId"`
	Disc       int    `json:"disc"`
	Number     int    `json:"number"`
	Duration   int    `json:"duration"` // seconds
	Format     string `json:"format"`
	Transcoded bool   `json:"transcoded"`

	// How the stream proxy serves it; never sent to the browser.
	PartKey string `json:"-"`
	Size    int64  `json:"-"`
	Mime    string `json:"-"`
	Ext     string `json:"-"`
}

type Results struct {
	Artists []Artist `json:"artists"`
	Albums  []Album  `json:"albums"`
	Tracks  []Track  `json:"tracks"`
}

type container struct {
	MachineIdentifier string
	TotalSize         int
	Directory         []struct{ Key, Type, Title string }
	Metadata          []metadata
	Hub               []struct {
		Type     string
		Metadata []metadata
	}
}

type metadata struct {
	RatingKey, Type, Title          string
	ParentRatingKey, ParentTitle    string
	GrandparentTitle, OriginalTitle string
	Thumb, ParentThumb              string
	Year, Index, ParentIndex        int
	Duration                        int // milliseconds
	LibrarySectionID                int
	Media                           []media

	// Playlists only.
	PlaylistType, Composite string
	Smart                   bool
}

type media struct {
	Container, AudioCodec string
	AudioChannels         int
	Part                  []struct {
		Key    string
		Size   int64
		Stream []struct{ StreamType, BitDepth, SamplingRate, Channels int }
	}
}

func (m metadata) artist() Artist { return Artist{m.RatingKey, m.Title} }

func (m metadata) album() Album { return Album{m.RatingKey, m.Title, m.ParentTitle, m.Year} }

func (m metadata) playlist() Playlist { return Playlist{m.RatingKey, m.Title, m.Smart} }

func (m metadata) track() Track {
	t := Track{
		ID: m.RatingKey, Title: m.Title, Artist: m.OriginalTitle, Album: m.ParentTitle,
		AlbumID: m.ParentRatingKey, Disc: m.ParentIndex, Number: m.Index,
		Duration: (m.Duration + 500) / 1000,
	}
	if t.Artist == "" {
		t.Artist = m.GrandparentTitle
	}
	var md media
	if len(m.Media) > 0 {
		md = m.Media[0]
	}
	codec, cont := strings.ToLower(md.AudioCodec), strings.ToLower(md.Container)
	channels, depth, rate := md.AudioChannels, 0, 0
	if len(md.Part) > 0 {
		t.PartKey, t.Size = md.Part[0].Key, md.Part[0].Size
		for _, s := range md.Part[0].Stream {
			if s.StreamType == 2 { // audio
				channels, depth, rate = max(channels, s.Channels), s.BitDepth, s.SamplingRate
				break
			}
		}
	}

	t.Format = strings.ToUpper(codec)
	if strings.HasPrefix(codec, "pcm") {
		t.Format = "WAV"
	}
	if depth > 0 && rate > 0 {
		t.Format += " " + strconv.Itoa(depth) + "/" + strconv.FormatFloat(float64(rate)/1000, 'f', -1, 64)
	}

	switch {
	case t.PartKey == "" || channels > 2:
	case codec == "flac" && cont == "flac":
		t.Mime, t.Ext = "audio/flac", "flac"
	case codec == "mp3" && cont == "mp3":
		t.Mime, t.Ext = "audio/mpeg", "mp3"
	case strings.HasPrefix(codec, "pcm") && cont == "wav":
		t.Mime, t.Ext = "audio/wav", "wav"
	case codec == "aac" && (cont == "mp4" || cont == "m4a"):
		t.Mime, t.Ext = "audio/m4a", "m4a"
	case codec == "aac" && (cont == "adts" || cont == "aac"):
		t.Mime, t.Ext = "audio/aac", "aac"
	}
	if t.Mime == "" {
		t.Transcoded, t.Mime, t.Ext, t.Size = true, "audio/mpeg", "mp3", 0
	}
	return t
}

// convert returns an empty, never nil, slice of the items of one type.
func convert[T any](ms []metadata, typ string, f func(metadata) T) []T {
	out := []T{}
	for _, m := range ms {
		if m.Type == typ {
			out = append(out, f(m))
		}
	}
	return out
}

func (c *Client) Libraries(ctx context.Context) ([]Library, error) {
	mc, err := c.get(ctx, "/library/sections", nil)
	if err != nil {
		return nil, err
	}
	out := []Library{}
	for _, d := range mc.Directory {
		if d.Type == "artist" {
			out = append(out, Library{d.Key, d.Title})
		}
	}
	return out, nil
}

// section lists one type of a library, optionally of one genre.
func (c *Client) section(ctx context.Context, library, typ, genre string, offset, limit int) (container, error) {
	q := "type=" + typ
	if genre != "" {
		// Genre of the album or of the artist. Plex reads these in order,
		// which url.Values.Encode would lose.
		g := url.QueryEscape(genre)
		q += "&push=1&album.genre=" + g + "&or=1&artist.genre=" + g + "&pop=1"
	}
	q += "&sort=titleSort&X-Plex-Container-Start=" + strconv.Itoa(offset) + "&X-Plex-Container-Size=" + strconv.Itoa(limit)
	return c.get(ctx, "/library/sections/"+library+"/all?"+q, nil)
}

func (c *Client) Artists(ctx context.Context, library string, offset, limit int) ([]Artist, int, error) {
	mc, err := c.section(ctx, library, "8", "", offset, limit)
	return convert(mc.Metadata, "artist", metadata.artist), mc.TotalSize, err
}

// Albums lists all albums, or those of a genre when one is given.
func (c *Client) Albums(ctx context.Context, library, genre string, offset, limit int) ([]Album, int, error) {
	mc, err := c.section(ctx, library, "9", genre, offset, limit)
	return convert(mc.Metadata, "album", metadata.album), mc.TotalSize, err
}

func (c *Client) GenreTracks(ctx context.Context, library, genre string, offset, limit int) ([]Track, int, error) {
	mc, err := c.section(ctx, library, "10", genre, offset, limit)
	return convert(mc.Metadata, "track", metadata.track), mc.TotalSize, err
}

// Genres is the union of the album and artist genres, which share their keys.
func (c *Client) Genres(ctx context.Context, library string) ([]Genre, error) {
	titles := map[string]string{}
	for _, typ := range []string{"9", "8"} {
		mc, err := c.get(ctx, "/library/sections/"+library+"/genre", url.Values{"type": {typ}})
		if err != nil {
			return nil, err
		}
		for _, d := range mc.Directory {
			titles[d.Key] = d.Title
		}
	}
	out := []Genre{}
	for id, title := range titles {
		out = append(out, Genre{id, title})
	}
	slices.SortFunc(out, func(a, b Genre) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)), strings.Compare(a.ID, b.ID))
	})
	return out, nil
}

func (c *Client) CreatePlaylist(ctx context.Context, title string, ids []string) error {
	server, err := c.get(ctx, "/", nil)
	if err != nil {
		return err
	}
	if server.MachineIdentifier == "" {
		return errors.New("missing Plex server identifier")
	}
	uri := "server://" + server.MachineIdentifier + "/com.plexapp.plugins.library/library/metadata/" + strings.Join(ids, ",")
	_, err = c.request(ctx, http.MethodPost, "/playlists", url.Values{
		"type": {"audio"}, "smart": {"0"}, "title": {title}, "uri": {uri},
	})
	return err
}

func (c *Client) Playlists(ctx context.Context, library string) ([]Playlist, error) {
	mc, err := c.get(ctx, "/playlists", url.Values{"playlistType": {"audio"}, "sectionID": {library}})
	if err != nil {
		return nil, err
	}
	return convert(mc.Metadata, "playlist", metadata.playlist), nil
}

// playlist returns an audio playlist; anything else is not found.
func (c *Client) playlist(ctx context.Context, id string) (metadata, error) {
	m, err := c.first(ctx, "/playlists/"+id)
	if err == nil && (m.Type != "playlist" || m.PlaylistType != "audio") {
		err = ErrNotFound
	}
	return m, err
}

func (c *Client) Playlist(ctx context.Context, id string) (Playlist, error) {
	m, err := c.playlist(ctx, id)
	return m.playlist(), err
}

// PlaylistTracks returns one page and the size of the playlist. Check with
// Playlist first that id is an audio playlist.
func (c *Client) PlaylistTracks(ctx context.Context, id string, offset, limit int) ([]Track, int, error) {
	mc, err := c.get(ctx, "/playlists/"+id+"/items", url.Values{
		"X-Plex-Container-Start": {strconv.Itoa(offset)},
		"X-Plex-Container-Size":  {strconv.Itoa(limit)},
	})
	return convert(mc.Metadata, "track", metadata.track), mc.TotalSize, err
}

func (c *Client) first(ctx context.Context, path string) (metadata, error) {
	mc, err := c.get(ctx, path, nil)
	if err == nil && len(mc.Metadata) == 0 {
		err = ErrNotFound
	}
	if err != nil {
		return metadata{}, err
	}
	return mc.Metadata[0], nil
}

func (c *Client) item(ctx context.Context, id string) (metadata, error) {
	return c.first(ctx, "/library/metadata/"+id)
}

// typed returns an item only if it is of the wanted type.
func (c *Client) typed(ctx context.Context, id, typ string) (metadata, error) {
	m, err := c.item(ctx, id)
	if err == nil && m.Type != typ {
		err = ErrNotFound
	}
	return m, err
}

// ArtistSection returns the library section of an artist; anything else is not found.
func (c *Client) ArtistSection(ctx context.Context, id string) (string, error) {
	m, err := c.typed(ctx, id, "artist")
	return strconv.Itoa(m.LibrarySectionID), err
}

// ArtistTracks returns one page of an artist's tracks, in the order of
// ArtistAlbums, and their number. Get section from ArtistSection.
func (c *Client) ArtistTracks(ctx context.Context, section, id string, offset, limit int) ([]Track, int, error) {
	// Not /allLeaves: see ArtistAlbums. Plex answers HTTP 500 to other track sorts.
	mc, err := c.get(ctx, "/library/sections/"+section+"/all", url.Values{
		"type": {"10"}, "artist.id": {id}, "sort": {"album.year:desc,album.titleSort,track.absoluteIndex"},
		"X-Plex-Container-Start": {strconv.Itoa(offset)}, "X-Plex-Container-Size": {strconv.Itoa(limit)},
	})
	return convert(mc.Metadata, "track", metadata.track), mc.TotalSize, err
}

func (c *Client) ArtistAlbums(ctx context.Context, id string) (Artist, []Album, error) {
	m, err := c.typed(ctx, id, "artist")
	if err != nil {
		return Artist{}, nil, err
	}
	// Not /children: that omits singles, EPs, live albums and compilations.
	mc, err := c.get(ctx, "/library/sections/"+strconv.Itoa(m.LibrarySectionID)+"/all", url.Values{
		"type": {"9"}, "artist.id": {id}, "sort": {"year:desc,titleSort"},
	})
	return m.artist(), convert(mc.Metadata, "album", metadata.album), err
}

func (c *Client) AlbumTracks(ctx context.Context, id string) (Album, []Track, error) {
	m, err := c.typed(ctx, id, "album")
	if err != nil {
		return Album{}, nil, err
	}
	kids, err := c.get(ctx, "/library/metadata/"+id+"/children", nil)
	if err != nil {
		return Album{}, nil, err
	}
	// Listings carry no stream details (bit depth, sample rate), so load the tracks themselves.
	tracks, err := c.Tracks(ctx, convert(kids.Metadata, "track", func(m metadata) string { return m.RatingKey }))
	return m.album(), tracks, err
}

// Tracks returns the tracks in the order of ids, which may repeat.
func (c *Client) Tracks(ctx context.Context, ids []string) ([]Track, error) {
	found := map[string]Track{}
	for chunk := range slices.Chunk(ids, 100) {
		mc, err := c.get(ctx, "/library/metadata/"+strings.Join(chunk, ","), nil)
		if err != nil {
			return nil, err
		}
		for _, m := range mc.Metadata {
			if m.Type == "track" {
				found[m.RatingKey] = m.track()
			}
		}
	}
	out := []Track{}
	for _, id := range ids {
		t, ok := found[id]
		if !ok {
			return nil, ErrNotFound
		}
		out = append(out, t)
	}
	return out, nil
}

// Timeline tells Plex what is being played, for its dashboard and play history.
// state is playing, paused or stopped; position and duration are in seconds.
func (c *Client) Timeline(ctx context.Context, trackID, state string, position, duration int) error {
	_, err := c.get(ctx, "/:/timeline", url.Values{
		"ratingKey": {trackID}, "key": {"/library/metadata/" + trackID}, "state": {state},
		"time": {strconv.Itoa(position * 1000)}, "duration": {strconv.Itoa(duration * 1000)},
	})
	return err
}

func (c *Client) Search(ctx context.Context, library, query string) (Results, error) {
	var all []metadata
	if query != "" {
		// Without a limit Plex returns only three hits per type.
		mc, err := c.get(ctx, "/hubs/search", url.Values{"query": {query}, "sectionId": {library}, "limit": {"30"}})
		if err != nil {
			return Results{}, err
		}
		for _, h := range mc.Hub {
			for _, m := range h.Metadata {
				// sectionId only ranks results, other libraries can still appear.
				if m.LibrarySectionID == 0 || strconv.Itoa(m.LibrarySectionID) == library {
					all = append(all, m)
				}
			}
		}
	}
	return Results{
		Artists: convert(all, "artist", metadata.artist),
		Albums:  convert(all, "album", metadata.album),
		Tracks:  convert(all, "track", metadata.track),
	}, nil
}
