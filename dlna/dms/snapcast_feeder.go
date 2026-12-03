package dms

// PoC (gstreamer-snapcast-rs, docs/dlna.md step 4): dms feeds a Snapcast session per
// item. The renderer's GET with "Accept: audio/x-snapcast-tcp" opens it (snapcast.go),
// and every renderer that gets the same item joins the same session.
//
// Feeding is behind SessionFeeder, so that it can be done in different ways:
//
//   - ProcessFeeder (this file): one helper process per session, which plays the
//     file into a named stream of the Snapcast server and obeys the stream's player
//     commands itself (play, pause, seek from the renderers, via the Snapcast
//     server). gstreamer-snapcast-rs's gst-snapcast-session is such a helper
//     (GStreamer with snapsink). dms stays pure Go: no cgo, no GStreamer bindings.
//   - DaemonFeeder (snapcast_daemon.go, the default): the Snapcast daemon starts and
//     supervises such helpers; sessions outlive dms.
//   - Later perhaps ffmpeg, feeding PCM into the Snapcast daemon's socket.

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// SessionFeeder plays items into Snapcast streams.
type SessionFeeder interface {
	// Open makes sure that a session plays the file at path as stream, and returns
	// once the stream exists on the Snapcast server (renderers can join it). An
	// open session for stream is reused. The session starts paused: the renderer's
	// Play starts it. itemURL ("" if none) is the item's ordinary URL, published as
	// the stream's metadata url: a renderer moved onto the stream by a Snapcast
	// controller reports it to its control point.
	Open(ctx context.Context, stream, path, itemURL string) error
}

// snapcastStreamName is the Snapcast stream of an item's session: the same item
// always gets the same stream, so every renderer joins the same session.
func snapcastStreamName(path string) string {
	sum := sha1.Sum([]byte(path))
	return "dms-" + hex.EncodeToString(sum[:6])
}

// feederProtocol is the first line of the helper's line protocol, version 1
// (docs/session-sender.md in gstreamer-snapcast-rs). stdout carries only
// "<word>[ <text>]" lines: this one first, then "ready <stream>" once the stream
// exists, "ended", "closing <reason>" and "error <text>"; unknown words are
// ignored. stderr is free text for the log. The helper ends when its stdin closes.
const feederProtocol = "snapcast-session 1"

// ProcessFeeder runs Command with the arguments "--paused <file> <stream>" appended,
// once per session. The helper speaks the line protocol above (feederProtocol) and
// exits by itself when the session is idle, or when dms is gone (its stdin closes).
type ProcessFeeder struct {
	// The helper and its fixed arguments, e.g.
	// ["gst-snapcast-session", "--idle-exit", "600"].
	Command []string
	// How long Open waits for the "ready" line.
	ReadyTimeout time.Duration

	mu       sync.Mutex
	sessions map[string]*feederSession
}

type feederSession struct {
	ready chan struct{} // closed when ready (or failed: see err)
	err   error
}

// Open implements SessionFeeder.
func (f *ProcessFeeder) Open(ctx context.Context, stream, path, itemURL string) error {
	f.mu.Lock()
	if f.sessions == nil {
		f.sessions = make(map[string]*feederSession)
	}
	s, running := f.sessions[stream]
	if !running {
		s = &feederSession{ready: make(chan struct{})}
		f.sessions[stream] = s
		go f.run(stream, path, itemURL, s)
	}
	f.mu.Unlock()

	timeout := f.ReadyTimeout
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	select {
	case <-s.ready:
		return s.err
	case <-time.After(timeout):
		return fmt.Errorf("session %s: not ready after %v", stream, timeout)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// run starts the helper for stream and waits for it to end.
func (f *ProcessFeeder) run(stream, path, itemURL string, s *feederSession) {
	var readyOnce sync.Once
	markReady := func(err error) {
		readyOnce.Do(func() {
			s.err = err
			close(s.ready)
		})
	}
	defer func() {
		f.mu.Lock()
		if f.sessions[stream] == s {
			delete(f.sessions, stream)
		}
		f.mu.Unlock()
	}()

	args := append(append([]string{}, f.Command[1:]...), "--paused", path, stream)
	if itemURL != "" {
		// gst-snapcast-session takes options after its arguments too.
		args = append(args, "--item-url", itemURL)
	}
	cmd := exec.Command(f.Command[0], args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		markReady(err)
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		markReady(err)
		return
	}
	// Never written to: the helper ends when it closes, i.e. when dms is gone (the
	// kernel closes it then). Referenced until Wait returns, or the garbage
	// collector would close it and end the helper.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		markReady(err)
		return
	}
	defer stdin.Close()
	if err := cmd.Start(); err != nil {
		markReady(fmt.Errorf("session feeder %s: %w", f.Command[0], err))
		return
	}
	slog.Info("snapcast session opening", "stream", stream, "path", path, "pid", cmd.Process.Pid)
	var logged sync.WaitGroup
	logged.Add(1)
	go func() {
		defer logged.Done()
		logHelper(stderr, stream)
	}()
	readProtocol(stdout, stream, func(err error) {
		markReady(err)
		if err != nil {
			cmd.Process.Kill()
		}
	})
	logged.Wait() // all reads done before Wait (os/exec)
	err = cmd.Wait()
	markReady(fmt.Errorf("session %s: the feeder ended before it was ready (%v)", stream, err))
	slog.Info("snapcast session closed", "stream", stream, "exit", err)
}

// readProtocol reads the helper's protocol lines until stdout closes. It calls ready
// with nil on "ready", and with an error if the first line isn't feederProtocol.
func readProtocol(r io.Reader, stream string, ready func(error)) {
	scanner := bufio.NewScanner(r)
	for first := true; scanner.Scan(); first = false {
		line := scanner.Text()
		if first {
			if line != feederProtocol {
				ready(fmt.Errorf("session %s: the feeder says %q, not %q", stream, line, feederProtocol))
			}
			continue
		}
		word, text, _ := strings.Cut(line, " ")
		switch word {
		case "ready":
			slog.Info("snapcast session ready", "stream", stream)
			ready(nil)
		case "error":
			slog.Error("snapcast session failed", "stream", stream, "error", text)
		default:
			slog.Info("snapcast session", "stream", stream, "event", line)
		}
	}
}

// logHelper logs the helper's free text (its stderr) until it closes.
func logHelper(r io.Reader, stream string) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		slog.Info("snapcast session", "stream", stream, "feeder", scanner.Text())
	}
}
