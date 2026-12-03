package dms

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestChooseSnapcastSession(t *testing.T) {
	const (
		tcp = "snapcast-tcp://{host}:1704/s?control=1705"
		ws  = "snapcast-ws://{host}:1780/s"
	)
	for _, c := range []struct {
		accept   string
		sessions []string
		want     string
	}{
		{"", []string{tcp}, ""},
		{"*/*", []string{tcp}, ""},
		{"audio/*", []string{tcp}, ""},
		{"audio/x-snapcast-tcp", []string{tcp}, tcp},
		{"Audio/X-Snapcast-TCP; q=0.9, */*", []string{tcp}, tcp},
		{"audio/flac, audio/x-snapcast-tcp", []string{tcp}, tcp},
		{"audio/x-snapcast-tcp;q=0, audio/*", []string{tcp}, ""},
		{"audio/x-snapcast-ws", []string{tcp}, ""},
		{"audio/x-snapcast", []string{tcp}, ""},
		// The renderer's preference (q) wins, the server's order breaks ties.
		{"audio/x-snapcast-tcp;q=0.5, audio/x-snapcast-ws", []string{tcp, ws}, ws},
		{"audio/x-snapcast-tcp, audio/x-snapcast-ws;q=0.9", []string{ws, tcp}, tcp},
		{"audio/x-snapcast-tcp, audio/x-snapcast-ws", []string{ws, tcp}, ws},
	} {
		r := httptest.NewRequest(http.MethodHead, "/res?path=a.flac", nil)
		if c.accept != "" {
			r.Header.Set("Accept", c.accept)
		}
		got, mt := chooseSnapcastSession(r, c.sessions)
		if got != c.want {
			t.Errorf("Accept %q, sessions %v: got %q, want %q", c.accept, c.sessions, got, c.want)
		}
		if got != "" && mt != SnapcastMimeType(got) {
			t.Errorf("Accept %q: MIME type %q for %q", c.accept, mt, got)
		}
	}
}

func TestProcessFeederOpensOnceAndReportsFailures(t *testing.T) {
	dir := t.TempDir()
	starts := dir + "/starts"
	// A stand-in helper: counts its starts, checks its arguments, is ready at once,
	// then lives a while.
	ok := &ProcessFeeder{Command: []string{"sh", "-c",
		`echo "$*" >> ` + starts + `; echo "snapcast-session 1"; echo "starting" >&2; echo "ready $3"; sleep 2`, "helper"}}
	for i := 0; i < 3; i++ {
		if err := ok.Open(context.Background(), "dms-1", "/music/a.flac", ""); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(starts)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "--paused /music/a.flac dms-1\n" {
		t.Errorf("one start with the session's arguments expected, got %q", got)
	}
	// The item's URL goes last, as an option.
	if err := ok.Open(context.Background(), "dms-7", "/music/g.flac", "http://h:1338/res?path=g"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(starts); !strings.HasSuffix(string(got), "--paused /music/g.flac dms-7 --item-url http://h:1338/res?path=g\n") {
		t.Errorf("--item-url expected last, got %q", got)
	}

	failing := &ProcessFeeder{Command: []string{"sh", "-c", "echo snapcast-session 1; echo error broken; exit 3"}}
	if err := failing.Open(context.Background(), "dms-2", "/music/b.flac", ""); err == nil {
		t.Error("a helper that exits before it is ready must fail Open")
	}
	missing := &ProcessFeeder{Command: []string{dir + "/no-such-helper"}}
	if err := missing.Open(context.Background(), "dms-3", "/music/c.flac", ""); err == nil {
		t.Error("a missing helper must fail Open")
	}
	slow := &ProcessFeeder{Command: []string{"sh", "-c", "sleep 5"}, ReadyTimeout: 200 * time.Millisecond}
	if err := slow.Open(context.Background(), "dms-4", "/music/d.flac", ""); err == nil {
		t.Error("a helper that never gets ready must fail Open after the timeout")
	}
	// The old helper's "Session ready", or another protocol version: refused, and
	// the helper is stopped.
	for i, helper := range []string{`echo "Session ready: x"; sleep 5`, `echo snapcast-session 2; echo ready x; sleep 5`} {
		start := time.Now()
		other := &ProcessFeeder{Command: []string{"sh", "-c", helper}}
		if err := other.Open(context.Background(), fmt.Sprintf("dms-5%d", i), "/music/e.flac", ""); err == nil {
			t.Errorf("%q: another protocol must fail Open", helper)
		}
		if time.Since(start) > 3*time.Second {
			t.Errorf("%q: not refused at once", helper)
		}
	}
	// The helper's stdin stays open while it runs (it ends when stdin closes): a
	// read on it times out instead of hitting the end.
	open := &ProcessFeeder{Command: []string{"bash", "-c",
		`read -t 1 _; [ $? -gt 128 ] || exit 1; echo snapcast-session 1; echo ready x; sleep 1`}}
	if err := open.Open(context.Background(), "dms-6", "/music/f.flac", ""); err != nil {
		t.Errorf("stdin closed or not a pipe: %v", err)
	}
}

func TestSnapcastStreamNameIsStablePerItem(t *testing.T) {
	a, b := snapcastStreamName("/music/a.flac"), snapcastStreamName("/music/b.flac")
	if a != snapcastStreamName("/music/a.flac") || a == b || !strings.HasPrefix(a, "dms-") {
		t.Errorf("names %q, %q", a, b)
	}
}
