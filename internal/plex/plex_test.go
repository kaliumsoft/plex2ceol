package plex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDirectOrTranscode(t *testing.T) {
	tests := []struct {
		container, codec string
		channels         int
		mime             string
		transcoded       bool
	}{
		{"flac", "flac", 2, "audio/flac", false},
		{"mp3", "mp3", 2, "audio/mpeg", false},
		{"wav", "pcm", 2, "audio/wav", false},
		{"wav", "pcm_s24le", 1, "audio/wav", false},
		{"mp4", "aac", 2, "audio/m4a", false},
		{"adts", "aac", 2, "audio/aac", false},
		{"flac", "flac", 6, "audio/mpeg", true},
		{"mp4", "alac", 2, "audio/mpeg", true},
		{"ogg", "vorbis", 2, "audio/mpeg", true},
		{"ogg", "opus", 2, "audio/mpeg", true},
		{"ogg", "flac", 2, "audio/mpeg", true},
		{"mkv", "aac", 2, "audio/mpeg", true},
		{"asf", "wmav2", 2, "audio/mpeg", true},
	}
	for _, tt := range tests {
		body, _ := json.Marshal(map[string]any{"Media": []any{map[string]any{
			"container": tt.container, "audioCodec": tt.codec, "audioChannels": tt.channels,
			"Part": []any{map[string]any{"key": "/library/parts/1/file"}},
		}}})
		var m metadata
		if err := json.Unmarshal(body, &m); err != nil {
			t.Fatal(err)
		}
		if got := m.track(); got.Transcoded != tt.transcoded || got.Mime != tt.mime {
			t.Errorf("%s/%s %dch: transcoded %v mime %s", tt.container, tt.codec, tt.channels, got.Transcoded, got.Mime)
		}
	}
}

func TestFormatLabel(t *testing.T) {
	var m metadata
	err := json.Unmarshal([]byte(`{"Media":[{"container":"flac","audioCodec":"flac","Part":[{"key":"/p",
		"Stream":[{"streamType":2,"bitDepth":24,"samplingRate":96000,"channels":2}]}]}]}`), &m)
	if err != nil || m.track().Format != "FLAC 24/96" {
		t.Fatalf("format %q, err %v", m.track().Format, err)
	}
}

func TestTimeline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const want = "/:/timeline?duration=200000&key=%2Flibrary%2Fmetadata%2F7&ratingKey=7&state=paused&time=30000"
		if r.URL.String() != want {
			t.Errorf("request %s", r.URL)
		}
		for name, value := range map[string]string{
			"X-Plex-Token": "s3cret", "X-Plex-Client-Identifier": "plex2ceol",
			"X-Plex-Product": "plex2ceol", "X-Plex-Device-Name": "Denon CEOL",
		} {
			if got := r.Header.Get(name); got != value {
				t.Errorf("%s %q", name, got)
			}
		}
		w.Write([]byte(`{"MediaContainer":{"size":0}}`))
	}))
	defer srv.Close()
	if err := New(srv.URL, "s3cret").Timeline(context.Background(), "7", "paused", 30, 200); err != nil {
		t.Fatal(err)
	}
}

func TestErrorsAndRedirects(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("redirect followed, token header %q", r.Header.Get("X-Plex-Token"))
	}))
	defer other.Close()
	var status int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != "s3cret" || strings.Contains(r.URL.String(), "s3cret") {
			t.Errorf("token not sent as header only: %s", r.URL)
		}
		if status == http.StatusFound {
			http.Redirect(w, r, other.URL, status)
			return
		}
		w.WriteHeader(status)
	}))
	c := New(srv.URL, "s3cret")
	for _, status = range []int{302, 401, 500} {
		_, err := c.Libraries(context.Background())
		online, msg := c.Status()
		if err == nil || strings.Contains(err.Error()+Message(err)+msg, "s3cret") || online != (status == 302) {
			t.Errorf("status %d: err %v, online %v", status, err, online)
		}
	}
	srv.Close()
	_, err := c.Libraries(context.Background())
	if err == nil || strings.Contains(err.Error(), "s3cret") || Message(err) != "cannot reach Plex" {
		t.Errorf("unreachable: %v", err)
	}
}

func TestStreamRetry(t *testing.T) {
	for _, code := range []int{503, 429, 404} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Header.Get("Range") != "bytes=12-" {
					t.Error("lost range")
				}
				if calls == 1 {
					w.WriteHeader(code)
					return
				}
				w.WriteHeader(http.StatusPartialContent)
			}))
			defer srv.Close()
			resp, err := New(srv.URL, "token").Stream(context.Background(), Track{PartKey: "/file"}, "bytes=12-", "")
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			want := 2
			if code == 404 {
				want = 1
			}
			if calls != want {
				t.Fatalf("got %d attempts, want %d", calls, want)
			}
		})
	}
}
