package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

type brokenAudio struct{ io.Reader }

func (b brokenAudio) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}
func (b brokenAudio) Close() error { return nil }

func TestAudioResume(t *testing.T) {
	data := bytes.Repeat([]byte("abcdefgh"), 400000)
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprint(partial), func(t *testing.T) {
			start := 0
			status := http.StatusOK
			if partial {
				start = 123
				status = http.StatusPartialContent
			}
			initial := &http.Response{StatusCode: status, Header: http.Header{"Etag": {`"version1"`}}, ContentLength: int64(len(data) - start), Body: brokenAudio{bytes.NewReader(data[start : start+1000000])}}
			if partial {
				initial.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(data)-1, len(data)))
			}
			calls := 0
			var out bytes.Buffer
			n, err := copyAudio(context.Background(), &out, initial, "1", true, func(ctx context.Context, r, v string) (*http.Response, error) {
				calls++
				if r != fmt.Sprintf("bytes=%d-%d", start+1000000, len(data)-1) || v != `"version1"` {
					t.Errorf("resume request %s %s", r, v)
				}
				return &http.Response{StatusCode: 206, Header: http.Header{"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", start+1000000, len(data)-1, len(data))}}, ContentLength: int64(len(data) - start - 1000000), Body: io.NopCloser(bytes.NewReader(data[start+1000000:]))}, nil
			})
			if err != nil || calls != 1 || n != int64(len(data)-start) || !bytes.Equal(out.Bytes(), data[start:]) {
				t.Fatalf("bytes=%d attempts=%d error=%v", n, calls, err)
			}
		})
	}
}

func TestAudioRejectsUnsafeResume(t *testing.T) {
	for _, status := range []int{200, 206} {
		initial := &http.Response{StatusCode: 200, Header: http.Header{}, ContentLength: 10, Body: brokenAudio{strings.NewReader("abc")}}
		var out bytes.Buffer
		_, err := copyAudio(context.Background(), &out, initial, "1", true, func(context.Context, string, string) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Range": {"bytes 0-9/10"}}, ContentLength: 10, Body: io.NopCloser(strings.NewReader("abcdefghij"))}, nil
		})
		if err == nil || out.String() != "abc" {
			t.Fatalf("unsafe output %q, error %v", out.String(), err)
		}
	}
}

func TestAudioRetryLimitAndTranscode(t *testing.T) {
	for _, direct := range []bool{false, true} {
		initial := &http.Response{StatusCode: 200, Header: http.Header{}, ContentLength: 10, Body: brokenAudio{strings.NewReader("abc")}}
		calls := 0
		_, err := copyAudio(context.Background(), io.Discard, initial, "1", direct, func(context.Context, string, string) (*http.Response, error) {
			calls++
			return nil, errors.New("offline")
		})
		want := 0
		if direct {
			want = 3
		}
		if err == nil || calls != want {
			t.Fatalf("direct=%v calls=%d error=%v", direct, calls, err)
		}
	}
}

func TestAudioCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	initial := &http.Response{StatusCode: 200, Header: http.Header{}, ContentLength: 10, Body: brokenAudio{strings.NewReader("abc")}}
	cancel()
	_, err := copyAudio(ctx, io.Discard, initial, "1", true, func(context.Context, string, string) (*http.Response, error) {
		t.Error("retried after cancellation")
		return nil, ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
