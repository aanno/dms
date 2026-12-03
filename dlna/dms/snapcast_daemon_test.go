package dms

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeDaemon answers one connection after another on dir/daemon.sock: Welcome to
// Hello, then answer(OpenSession) for the request.
func fakeDaemon(t *testing.T, answer func(req map[string]any) (byte, any)) string {
	t.Helper()
	dir := t.TempDir()
	l, err := net.Listen("unix", filepath.Join(dir, "daemon.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			r := bufio.NewReader(conn)
			var hello map[string]any
			if _, err := readFrame(r, frameHello, &hello); err != nil || hello["version"] != float64(daemonProtocolVersion) {
				t.Errorf("hello %v: %v", hello, err)
				conn.Close()
				continue
			}
			writeFrame(conn, frameWelcome, map[string]any{"version": daemonProtocolVersion, "daemon_version": "test"})
			var req map[string]any
			if _, err := readFrame(r, frameOpenSession, &req); err != nil {
				t.Errorf("open session: %v", err)
			}
			kind, payload := answer(req)
			writeFrame(conn, kind, payload)
			conn.Close()
		}
	}()
	return dir
}

func TestDaemonFeederOpensSessionsThroughTheDaemon(t *testing.T) {
	var got map[string]any
	dir := fakeDaemon(t, func(req map[string]any) (byte, any) {
		got = req
		if strings.HasPrefix(req["path"].(string), "/bad/") {
			return frameError, map[string]any{"kind": "SessionFailed", "message": "session x: cannot decode"}
		}
		return frameSessionOpened, map[string]any{"stream": req["stream"], "pid": 42, "reused": false}
	})
	f := &DaemonFeeder{Port: 2704, ControlPort: 2705, Dir: dir}
	if err := f.Open(context.Background(), "dms-1", "/music/a.flac", ""); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	if string(b) != `{"control_tcp_port":2705,"path":"/music/a.flac","port":2704,"stream":"dms-1"}` {
		t.Errorf("request %s", b)
	}
	if err := f.Open(context.Background(), "dms-3", "/music/c.flac", "http://h:1338/res?path=c"); err != nil {
		t.Fatal(err)
	}
	if got["url"] != "http://h:1338/res?path=c" {
		t.Errorf("the item's url expected in %v", got)
	}
	err := f.Open(context.Background(), "dms-2", "/bad/b.flac", "")
	if err == nil || !strings.Contains(err.Error(), "cannot decode") {
		t.Errorf("the daemon's error expected, got %v", err)
	}
}

func TestDaemonFeederNamesAMissingDaemon(t *testing.T) {
	t.Setenv("GST_SNAPCAST_DAEMON", "/nonexistent/gst-snapcast-daemon")
	f := &DaemonFeeder{Dir: t.TempDir(), ReadyTimeout: time.Second}
	err := f.Open(context.Background(), "dms-1", "/music/a.flac", "")
	if err == nil || !strings.Contains(err.Error(), "GST_SNAPCAST_DAEMON") {
		t.Errorf("a hint at GST_SNAPCAST_DAEMON expected, got %v", err)
	}
}
