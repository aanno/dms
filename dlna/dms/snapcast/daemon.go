package snapcast

// The sessions come from gstreamer-snapcast-rs's per-user Snapcast daemon
// (gst-snapcast-daemon). dms asks it for a session over its Unix socket; the daemon
// starts and supervises the session helper (gst-snapcast-session). Sessions outlive
// dms: a restarted dms finds them again, because the daemon answers a request for a
// running stream with its session. If no daemon answers, dms starts one, as
// snapsink does.
//
// The socket's protocol (gst-snapcast-engine's ipc module, version 2): frames of a
// type byte, the payload length as uint32 little endian, and a JSON payload. dms
// sends Hello, reads Welcome, sends OpenSession, and reads SessionOpened or Error.

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

const (
	daemonProtocolVersion = 2
	daemonBinary          = "gst-snapcast-daemon"
	// How long dms waits for a daemon it started to listen (as snapsink).
	daemonSpawnWait = 5 * time.Second
	maxFrameLen     = 4 << 20

	frameHello         = 1
	frameWelcome       = 2
	frameError         = 5
	frameOpenSession   = 9
	frameSessionOpened = 10
)

// daemon opens sessions through the Snapcast daemon.
type daemon struct {
	// The Snapcast server's stream and control ports (from -snapcastStream).
	Port, ControlPort uint16
	// The daemon's directory; default $XDG_RUNTIME_DIR/gst-snapcast.
	Dir string
	// How long Open waits for the daemon's answer.
	ReadyTimeout time.Duration
}

type daemonError struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

func (e *daemonError) Error() string { return e.Message }

// daemonDir is the daemon's directory, as the daemon and snapsink find it.
func daemonDir() (string, error) {
	base := os.Getenv("XDG_RUNTIME_DIR")
	if base == "" {
		return "", errors.New("XDG_RUNTIME_DIR is not set: no Snapcast daemon")
	}
	return filepath.Join(base, "gst-snapcast"), nil
}

// Open makes sure that a session plays the file at path as stream, and returns
// once the stream exists on the Snapcast server (renderers can join it). The
// daemon reuses an open session for stream. The session starts paused: the
// renderer's Play starts it. itemURL ("" if none) is the item's ordinary URL,
// published as the stream's metadata url: a renderer moved onto the stream by a
// Snapcast controller reports it to its control point.
func (f *daemon) Open(ctx context.Context, stream, path, itemURL string) error {
	timeout := f.ReadyTimeout
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	dir := f.Dir
	if dir == "" {
		var err error
		if dir, err = daemonDir(); err != nil {
			return err
		}
	}
	conn, err := connectOrSpawn(ctx, dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		conn.SetDeadline(deadline)
	}
	r := bufio.NewReader(conn)
	if err := writeFrame(conn, frameHello, map[string]any{
		"version": daemonProtocolVersion, "pid": os.Getpid(), "log_id": "dms",
	}); err != nil {
		return fmt.Errorf("snapcast daemon: %w", err)
	}
	if _, err := readFrame(r, frameWelcome, nil); err != nil {
		return fmt.Errorf("snapcast daemon: %w", err)
	}
	open := map[string]any{
		"stream": stream, "path": path, "port": f.Port, "control_tcp_port": f.ControlPort,
	}
	if itemURL != "" {
		open["url"] = itemURL // optional: older daemons ignore it
	}
	if err := writeFrame(conn, frameOpenSession, open); err != nil {
		return fmt.Errorf("snapcast daemon: %w", err)
	}
	var opened struct {
		Pid    int  `json:"pid"`
		Reused bool `json:"reused"`
	}
	if _, err := readFrame(r, frameSessionOpened, &opened); err != nil {
		return fmt.Errorf("session %s: %w", stream, err)
	}
	slog.Info("snapcast session ready", "stream", stream, "pid", opened.Pid, "reused", opened.Reused)
	return nil
}

// connectOrSpawn connects to the daemon's socket in dir; if nobody listens, it
// starts the daemon and waits (bounded) until it does.
func connectOrSpawn(ctx context.Context, dir string) (net.Conn, error) {
	socket := filepath.Join(dir, "daemon.sock")
	nobodyListens := func(err error) bool {
		return errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED)
	}
	conn, err := net.Dial("unix", socket)
	if err == nil || !nobodyListens(err) {
		return conn, err
	}
	if err := spawnDaemon(dir); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(daemonSpawnWait)
	for {
		conn, err := net.Dial("unix", socket)
		if err == nil || !nobodyListens(err) || time.Now().After(deadline) {
			if err != nil {
				err = fmt.Errorf("started %s, but it doesn't listen on %s (%w); see %s",
					daemonBinary, socket, err, filepath.Join(dir, "daemon.log"))
			}
			return conn, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// checkDaemon tells at startup whether sessions can open, rather than each
// session failing later: dms can start the daemon (GST_SNAPCAST_DAEMON, or
// gst-snapcast-daemon on PATH), or a daemon already listens in dir (e.g. one
// started as gst-snapcast-daemon.service).
func checkDaemon(dir string) error {
	if binary := os.Getenv("GST_SNAPCAST_DAEMON"); binary != "" {
		if _, err := exec.LookPath(binary); err != nil {
			return fmt.Errorf("GST_SNAPCAST_DAEMON: %w", err)
		}
		return nil
	}
	if _, err := exec.LookPath(daemonBinary); err == nil {
		return nil
	}
	socket := filepath.Join(dir, "daemon.sock")
	// The daemon closes a connection without Hello silently.
	conn, err := net.DialTimeout("unix", socket, time.Second)
	if err != nil {
		return fmt.Errorf("%s isn't on PATH, and no daemon listens on %s (%w); "+
			"install it, set GST_SNAPCAST_DAEMON, or start the daemon before dms",
			daemonBinary, socket, err)
	}
	conn.Close()
	slog.Info("gst-snapcast-daemon isn't on PATH: sessions open only while the running daemon runs", "socket", socket)
	return nil
}

// spawnDaemon starts the daemon, detached from dms's process group (a Ctrl-C for
// dms must not stop it: the sessions outlive dms).
func spawnDaemon(dir string) error {
	binary := os.Getenv("GST_SNAPCAST_DAEMON")
	if binary == "" {
		binary = daemonBinary
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	cmd := exec.Command(binary, "--log", filepath.Join(dir, "daemon.log"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("cannot start %s (%w); install it or set GST_SNAPCAST_DAEMON", binary, err)
	}
	slog.Info("started the Snapcast daemon", "pid", cmd.Process.Pid)
	go cmd.Wait() // reap it, should dms outlive it
	return nil
}

func writeFrame(w io.Writer, kind byte, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	frame := make([]byte, 5, 5+len(body))
	frame[0] = kind
	binary.LittleEndian.PutUint32(frame[1:], uint32(len(body)))
	_, err = w.Write(append(frame, body...))
	return err
}

// readFrame reads one frame, which must be of type want (decoded into out, if
// not nil) or an Error (returned as *daemonError).
func readFrame(r io.Reader, want byte, out any) (byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return 0, errors.New("the daemon closed the connection")
		}
		return 0, err
	}
	n := binary.LittleEndian.Uint32(header[1:])
	if n > maxFrameLen {
		return 0, fmt.Errorf("frame of %d bytes", n)
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return 0, err
	}
	switch header[0] {
	case want:
		if out != nil {
			return want, json.Unmarshal(body, out)
		}
		return want, nil
	case frameError:
		var e daemonError
		if err := json.Unmarshal(body, &e); err != nil {
			return frameError, err
		}
		if e.Kind == "Protocol" && want == frameSessionOpened {
			e.Message += " (a daemon without sessions: update gst-snapcast-daemon)"
		}
		return frameError, &e
	default:
		return header[0], fmt.Errorf("unexpected frame type %d", header[0])
	}
}
