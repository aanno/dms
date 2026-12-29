package snapcast

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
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

func TestDaemonOpensSessionsThroughTheDaemon(t *testing.T) {
	var got map[string]any
	dir := fakeDaemon(t, func(req map[string]any) (byte, any) {
		got = req
		if strings.HasPrefix(req["path"].(string), "/bad/") {
			return frameError, map[string]any{"kind": "SessionFailed", "message": "session x: cannot decode"}
		}
		return frameSessionOpened, map[string]any{"stream": req["stream"], "pid": 42, "reused": false}
	})
	f := &daemon{Port: 2704, ControlPort: 2705, Dir: dir}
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

func TestDaemonNamesAMissingDaemon(t *testing.T) {
	t.Setenv("GST_SNAPCAST_DAEMON", "/nonexistent/gst-snapcast-daemon")
	f := &daemon{Dir: t.TempDir(), ReadyTimeout: time.Second}
	err := f.Open(context.Background(), "dms-1", "/music/a.flac", "")
	if err == nil || !strings.Contains(err.Error(), "GST_SNAPCAST_DAEMON") {
		t.Errorf("a hint at GST_SNAPCAST_DAEMON expected, got %v", err)
	}
}

func TestCheckDaemon(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "gst-snapcast-daemon")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	notExecutable := filepath.Join(dir, "not-executable")
	if err := os.WriteFile(notExecutable, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	noDaemon := t.TempDir()
	listening := t.TempDir()
	l, err := net.Listen("unix", filepath.Join(listening, "daemon.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })

	for _, c := range []struct {
		name, env, path, dir string
		ok                   bool
	}{
		{"GST_SNAPCAST_DAEMON", binary, "", noDaemon, true},
		{"GST_SNAPCAST_DAEMON missing", filepath.Join(dir, "missing"), "", listening, false},
		{"GST_SNAPCAST_DAEMON not executable", notExecutable, "", listening, false},
		{"on PATH", "", dir, noDaemon, true},
		{"a running daemon", "", t.TempDir(), listening, true},
		{"neither", "", t.TempDir(), noDaemon, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("GST_SNAPCAST_DAEMON", c.env)
			t.Setenv("PATH", c.path)
			if err := checkDaemon(c.dir); (err == nil) != c.ok {
				t.Errorf("ok %v expected, got %v", c.ok, err)
			}
		})
	}
}
