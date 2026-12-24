package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
)

// copyAudio reads ahead by up to eight 1 MiB chunks. The producer owns all
// upstream bodies. Canceling the request stops downloads when the renderer leaves.
func copyAudio(ctx context.Context, w io.Writer, initial *http.Response, track string, direct bool, open func(context.Context, string, string) (*http.Response, error)) (int64, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type chunk struct {
		data []byte
		err  error
	}
	chunks := make(chan chunk, 8)
	go func() {
		defer close(chunks)
		resp := initial
		defer func() { resp.Body.Close() }()
		send := func(c chunk) bool {
			select {
			case chunks <- c:
				return true
			case <-ctx.Done():
				return false
			}
		}
		start, end, total := int64(0), initial.ContentLength-1, initial.ContentLength
		resumable := direct && initial.StatusCode == http.StatusOK && total > 0
		if initial.StatusCode == http.StatusPartialContent {
			start, end, total, resumable = audioRange(initial)
			resumable = resumable && direct
		}
		expected := initial.ContentLength
		validator := initial.Header.Get("ETag")
		if len(validator) >= 2 && validator[:2] == "W/" {
			validator = ""
		}
		if validator == "" {
			validator = initial.Header.Get("Last-Modified")
		}
		var received int64
		attempts := 0
		for {
			data := make([]byte, 1<<20)
			n, err := io.ReadFull(resp.Body, data)
			received += int64(n)
			if n > 0 && !send(chunk{data: data[:n]}) {
				return
			}
			if err == nil {
				continue
			}
			if (err == io.EOF || err == io.ErrUnexpectedEOF) && (expected < 0 || received == expected) {
				return
			}
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			if !resumable || received >= expected || ctx.Err() != nil {
				send(chunk{err: err})
				return
			}
			resp.Body.Close()
			for {
				if attempts >= 3 {
					send(chunk{err: fmt.Errorf("Plex stream recovery exhausted: %w", err)})
					return
				}
				attempts++
				slog.Warn("resuming Plex audio stream", "track", track, "attempt", attempts, "offset", start+received, "expected_bytes", expected)
				timer := time.NewTimer(time.Duration(attempts) * 250 * time.Millisecond)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
				next, openErr := open(ctx, fmt.Sprintf("bytes=%d-%d", start+received, end), validator)
				if openErr != nil {
					err = openErr
					continue
				}
				from, to, size, valid := audioRange(next)
				if !valid || from != start+received || to != end || size != total {
					next.Body.Close()
					send(chunk{err: fmt.Errorf("Plex refused safe stream resume at byte %d (status %d)", start+received, next.StatusCode)})
					return
				}
				resp = next
				slog.Info("Plex audio stream resumed", "track", track, "offset", from)
				break
			}
		}
	}()
	var written int64
	for {
		select {
		case <-ctx.Done():
			return written, ctx.Err()
		case c, ok := <-chunks:
			if !ok {
				return written, nil
			}
			if c.err != nil {
				return written, c.err
			}
			n, err := w.Write(c.data)
			written += int64(n)
			if err != nil {
				return written, err
			}
			if n != len(c.data) {
				return written, io.ErrShortWrite
			}
		}
	}
}

func audioRange(resp *http.Response) (start, end, total int64, valid bool) {
	if resp.StatusCode != http.StatusPartialContent {
		return
	}
	n, err := fmt.Sscanf(resp.Header.Get("Content-Range"), "bytes %d-%d/%d", &start, &end, &total)
	valid = err == nil && n == 3 && start >= 0 && end >= start && total > end && resp.ContentLength == end-start+1
	return
}
