package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// sseFrame is one server-sent event of a /query/subscribe stream.
type sseFrame struct {
	event string
	data  []byte
}

// eventStream is an open windowed live view (any's docs/04-events.md).
// frames closes when the stream ends; err then says why.
type eventStream struct {
	frames chan sseFrame
	err    error
	cancel context.CancelFunc
}

func (s *eventStream) Close() { s.cancel() }

// awaitSnapshot reads through the snapshot frame and returns it: from
// there on every change reaches the stream.
func (s *eventStream) awaitSnapshot(timeout time.Duration) (sseFrame, error) {
	t := time.NewTimer(timeout)
	defer t.Stop()
	for {
		select {
		case f, ok := <-s.frames:
			if !ok {
				return sseFrame{}, s.err
			}
			if f.event == "snapshot" {
				return f, nil
			}
		case <-t.C:
			return sseFrame{}, &streamEndError{"no snapshot within " + timeout.String()}
		}
	}
}

// streamEndError: the stream ended in a way that means "open a fresh
// one": the server restarted, logged out or dropped the subscription, the
// connection was cut, or it went silent past the keepalives.
type streamEndError struct{ reason string }

func (e *streamEndError) Error() string { return "event stream ended: " + e.reason }

// errObjectDeleted: the object behind a per-object stream is gone.
var errObjectDeleted = errors.New("object deleted")

// streamStall bounds a stream's silence: the server sends a keepalive
// every 25s, so a longer one is a hung app.
var streamStall = 60 * time.Second

// maxFrameLine caps one line of a frame.
var maxFrameLine = 32 << 20

// Subscribe opens a windowed live view (POST …/query/subscribe) whose
// frames arrive until it is closed, the server ends it or it stalls. Only
// the open is bounded by openTimeout. A refusal, at the open or as
// closed{open_failed}, is an *apiError for a 4xx and a *streamEndError,
// reopened like any stream end, for a 5xx.
func (c *Client) Subscribe(path string, q Query, openTimeout time.Duration) (*eventStream, error) {
	b, err := json.Marshal(q)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+path, bytes.NewReader(b))
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	// The open timer covers the headers and an error body; the client's
	// own timeout would cut the stream.
	open := time.AfterFunc(openTimeout, cancel)
	resp, err := (&http.Client{Transport: c.hc.Transport}).Do(req)
	if err != nil {
		open.Stop()
		cancel()
		return nil, err
	}
	if resp.StatusCode >= 300 {
		data, _ := io.ReadAll(resp.Body)
		open.Stop()
		resp.Body.Close()
		cancel()
		return nil, openError(decodeError(resp.StatusCode, data).(*apiError))
	}
	if !open.Stop() {
		// The timer fired as the headers came: the stream is cancelled.
		resp.Body.Close()
		cancel()
		return nil, &streamEndError{"open timed out"}
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("%s answered %q, not an event stream", path, ct)
	}
	s := &eventStream{frames: make(chan sseFrame), cancel: cancel}
	go s.read(ctx, resp.Body)
	return s, nil
}

// read parses the SSE wire into frames; keepalive comments only feed the
// stall watchdog, which never counts time spent waiting for the reader.
func (s *eventStream) read(ctx context.Context, body io.ReadCloser) {
	defer close(s.frames)
	defer body.Close()
	var stalled atomic.Bool
	wd := time.AfterFunc(streamStall, func() { stalled.Store(true); s.cancel() })
	defer wd.Stop()
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, min(64<<10, maxFrameLine)), maxFrameLine)
	var f sseFrame
	var data [][]byte
	for sc.Scan() {
		wd.Reset(streamStall)
		line := sc.Bytes()
		switch {
		case len(line) == 0:
			if f.event == "" && data == nil {
				continue
			}
			f.data = bytes.Join(data, []byte("\n"))
			if f.event == "closed" {
				s.err = closedError(f.data)
				return
			}
			wd.Stop()
			select {
			case s.frames <- f:
			case <-ctx.Done():
			}
			wd.Reset(streamStall)
			f, data = sseFrame{}, nil
		case line[0] == ':':
		default:
			field, value, _ := bytes.Cut(line, []byte(":"))
			value = bytes.TrimPrefix(value, []byte(" "))
			switch string(field) {
			case "event":
				f.event = string(value)
			case "data":
				data = append(data, bytes.Clone(value))
			}
		}
	}
	switch {
	case stalled.Load():
		s.err = &streamEndError{"silent for " + streamStall.String()}
	case errors.Is(sc.Err(), bufio.ErrTooLong):
		// A reopen would read the same frame again.
		s.err = fmt.Errorf("event stream frame over %d bytes: %w", maxFrameLine, sc.Err())
	case sc.Err() != nil:
		s.err = &streamEndError{sc.Err().Error()}
	default:
		s.err = &streamEndError{"cut without a closed frame"}
	}
}

// closedError maps a closed frame to why the stream ended: the object is
// gone, the open failed (the frame carries the error envelope), or the
// server asks for a fresh stream.
func closedError(data []byte) error {
	var c struct {
		Reason  string `json:"reason"`
		Status  int    `json:"status"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(data, &c)
	switch c.Reason {
	case "object_deleted":
		return errObjectDeleted
	case "open_failed":
		return openError(&apiError{Status: c.Status, Code: c.Code, Message: c.Message})
	}
	return &streamEndError{c.Reason}
}

// openError is how a failed open ends, refused at once or after the
// stream committed alike: any's events contract retries a 5xx and
// refuses on a 4xx (401 auth.required still counts as transient).
func openError(e *apiError) error {
	if e.Status >= 500 {
		return &streamEndError{"open failed: " + e.Error()}
	}
	return e
}
