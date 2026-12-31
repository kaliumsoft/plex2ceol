// Package plex is a small client for the Plex music API.
package plex

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

var ErrNotFound = errors.New("not found in Plex")

type statusError int

func (s statusError) Error() string {
	if s == http.StatusUnauthorized || s == http.StatusForbidden {
		return "Plex rejected the token (check PLEX_TOKEN)"
	}
	return fmt.Sprintf("Plex answered with HTTP %d", int(s))
}

// Message is the text for a user. Transport errors are not shown: they carry internal URLs.
func Message(err error) string {
	var s statusError
	switch {
	case errors.Is(err, ErrNotFound):
		return ErrNotFound.Error()
	case errors.As(err, &s):
		return s.Error()
	}
	return "cannot reach Plex"
}

type Client struct {
	base, token string
	http        *http.Client

	mu     sync.Mutex
	online bool
	errMsg string
}

func New(base, token string) *Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	tr.TLSHandshakeTimeout = 5 * time.Second
	tr.ResponseHeaderTimeout = 30 * time.Second
	tr.DisableCompression = true // Content-Length must reach the renderer unchanged
	return &Client{
		base:   base,
		token:  token,
		errMsg: "not contacted yet",
		http: &http.Client{
			Transport: tr,
			// Go would forward X-Plex-Token to wherever a redirect points.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Status is the result of the latest API call.
func (c *Client) Status() (online bool, errMsg string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.online, c.errMsg
}

// Watch keeps Status current until ctx ends.
func (c *Client) Watch(ctx context.Context, every time.Duration) {
	for {
		c.Libraries(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

func (c *Client) setStatus(err error) {
	var s statusError
	down := err != nil && !errors.Is(err, ErrNotFound) &&
		(!errors.As(err, &s) || s >= 500 || s == http.StatusUnauthorized || s == http.StatusForbidden)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.online, c.errMsg = !down, ""
	if down {
		c.errMsg = Message(err)
	}
}

func (c *Client) do(ctx context.Context, method, path string, q url.Values, header http.Header) (*http.Response, error) {
	// Paths come from Plex; one not starting with "/" could move the token to another host.
	if !strings.HasPrefix(path, "/") {
		return nil, ErrNotFound
	}
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return nil, err
	}
	if header != nil {
		req.Header = header
	}
	req.Header.Set("X-Plex-Token", c.token)
	req.Header.Set("X-Plex-Client-Identifier", "plex2ceol")
	req.Header.Set("X-Plex-Product", "plex2ceol")
	req.Header.Set("X-Plex-Device-Name", "Denon CEOL")
	return c.http.Do(req)
}

func (c *Client) get(ctx context.Context, path string, q url.Values) (container, error) {
	return c.request(ctx, http.MethodGet, path, q)
}

func (c *Client) request(ctx context.Context, method, path string, q url.Values) (mc container, err error) {
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	defer func() {
		if ctx.Err() == nil { // a browser leaving says nothing about Plex
			c.setStatus(err)
		}
	}()
	resp, err := c.do(tctx, method, path, q, http.Header{"Accept": {"application/json"}})
	if err != nil {
		return mc, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return mc, ErrNotFound
	case resp.StatusCode != http.StatusOK:
		return mc, statusError(resp.StatusCode)
	}
	var body struct{ MediaContainer container }
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return mc, fmt.Errorf("decoding Plex response: %w", err)
	}
	return body.MediaContainer, nil
}

// Stream opens the audio of a track. The caller closes the body.
func (c *Client) Stream(ctx context.Context, t Track, rangeHeader, ifRange string) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		resp, err := c.streamOnce(ctx, t, rangeHeader, ifRange)
		if ctx.Err() != nil || attempt == 2 || err == nil && resp.StatusCode != 429 && resp.StatusCode < 500 {
			return resp, err
		}
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		slog.Warn("retrying Plex audio stream", "track", t.ID, "attempt", attempt+1, "status", status, "failed", err != nil, "delay", time.Duration(attempt+1)*time.Second)
		if resp != nil {
			resp.Body.Close()
		}
		timer := time.NewTimer(time.Duration(attempt+1) * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func (c *Client) streamOnce(ctx context.Context, t Track, rangeHeader, ifRange string) (*http.Response, error) {
	h := http.Header{}
	if rangeHeader != "" {
		h.Set("Range", rangeHeader)
	}
	if ifRange != "" {
		h.Set("If-Range", ifRange)
	}
	if !t.Transcoded {
		return c.do(ctx, http.MethodGet, t.PartKey, nil, h)
	}
	// The transcoder picks its client profile by platform and may refuse an unknown one.
	h.Set("X-Plex-Platform", "Chrome")
	return c.do(ctx, http.MethodGet, "/music/:/transcode/universal/start.mp3", url.Values{
		"path": {"/library/metadata/" + t.ID}, "mediaIndex": {"0"}, "partIndex": {"0"},
		"protocol": {"http"}, "directPlay": {"0"}, "directStream": {"0"},
		"musicBitrate": {"320"}, "session": {rand.Text()},
	}, h)
}

// Art opens the cover of an item. The caller closes the body.
func (c *Client) Art(ctx context.Context, id string) (*http.Response, error) {
	m, err := c.item(ctx, id)
	if err != nil {
		return nil, err
	}
	if m.Thumb == "" {
		return c.photo(ctx, m.ParentThumb)
	}
	return c.photo(ctx, m.Thumb)
}

// PlaylistArt opens the collage of a playlist. The caller closes the body.
func (c *Client) PlaylistArt(ctx context.Context, id string) (*http.Response, error) {
	m, err := c.playlist(ctx, id)
	if err != nil {
		return nil, err
	}
	return c.photo(ctx, m.Composite)
}

func (c *Client) photo(ctx context.Context, thumb string) (*http.Response, error) {
	// do cannot check a path sent as a parameter, and Plex would fetch an absolute URL.
	if !strings.HasPrefix(thumb, "/") {
		return nil, ErrNotFound
	}
	// Originals are too heavy for an album grid and for the CEOL.
	return c.do(ctx, http.MethodGet, "/photo/:/transcode", url.Values{
		"width": {"480"}, "height": {"480"}, "minSize": {"1"}, "upscale": {"0"}, "url": {thumb},
	}, nil)
}
