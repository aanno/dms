package snapcast

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/anacrolix/dms/dlna/dms"
)

const (
	tcp = "snapcast-tcp://{host}:1704/{stream}?control=1705"
	ws  = "snapcast-ws://{host}:1780/{stream}"
)

// fakeSessions records the sessions opened, or fails.
type fakeSessions struct {
	opened []string // "stream path itemURL"
	err    error
}

func (f *fakeSessions) Open(_ context.Context, stream, path, itemURL string) error {
	if f.err != nil {
		return f.err
	}
	f.opened = append(f.opened, stream+" "+path+" "+itemURL)
	return nil
}

func song() dms.RepresentationItem {
	return dms.RepresentationItem{Path: "album/song.flac", RealPath: "/music/album/song.flac", MimeType: "audio/flac"}
}

func offer(t *testing.T, rep *Representation, method string, item dms.RepresentationItem, mimeType string) (string, bool, error) {
	t.Helper()
	r := httptest.NewRequest(method, "http://192.0.2.1:1338/res?path=album%2Fsong.flac", nil)
	body, ok, err := rep.Offer(r, item, mimeType)
	return string(body), ok, err
}

func TestNewRefusesOtherURIs(t *testing.T) {
	for _, templates := range [][]string{nil, {"http://{host}/x"}, {tcp, "snapcast://h/x"}} {
		if _, err := New(templates); err == nil {
			t.Errorf("%v: an error expected", templates)
		}
	}
}

func TestMimeTypesFollowTheTemplates(t *testing.T) {
	rep := &Representation{templates: []string{ws, tcp, "snapcast-tcp://h:2704/x"}}
	if got := rep.MimeTypes(); !slices.Equal(got, []string{"audio/x-snapcast-ws", "audio/x-snapcast-tcp"}) {
		t.Errorf("got %v", got)
	}
	if MimeType("Snapcast-TCP://h/x") != "audio/x-snapcast-tcp" || MimeType("h/x") != "" {
		t.Error("MimeType")
	}
}

func TestGetOpensTheItemsSession(t *testing.T) {
	sessions := &fakeSessions{}
	rep := &Representation{templates: []string{tcp, ws}, sessions: sessions}
	stream := streamName("album/song.flac")

	body, ok, err := offer(t, rep, http.MethodHead, song(), "audio/x-snapcast-ws")
	if err != nil || !ok || body != "snapcast-ws://192.0.2.1:1780/"+stream+"\n" {
		t.Errorf("HEAD: %q %v %v", body, ok, err)
	}
	if len(sessions.opened) != 0 {
		t.Errorf("HEAD must not open a session: %v", sessions.opened)
	}

	body, ok, err = offer(t, rep, http.MethodGet, song(), "audio/x-snapcast-tcp")
	if err != nil || !ok || body != "snapcast-tcp://192.0.2.1:1704/"+stream+"?control=1705\n" {
		t.Errorf("GET: %q %v %v", body, ok, err)
	}
	want := stream + " /music/album/song.flac http://192.0.2.1:1338/res?path=album%2Fsong.flac"
	if !slices.Equal(sessions.opened, []string{want}) {
		t.Errorf("opened %v, want %q", sessions.opened, want)
	}
}

func TestOnlyAudioItems(t *testing.T) {
	sessions := &fakeSessions{}
	rep := &Representation{templates: []string{tcp}, sessions: sessions}
	video := song()
	video.MimeType = "video/mp4"
	if _, ok, err := offer(t, rep, http.MethodGet, video, "audio/x-snapcast-tcp"); ok || err != nil {
		t.Errorf("a video item: %v %v", ok, err)
	}
	if len(sessions.opened) != 0 {
		t.Errorf("opened %v", sessions.opened)
	}
}

func TestAFailedSessionLeavesTheMedia(t *testing.T) {
	rep := &Representation{templates: []string{tcp}, sessions: &fakeSessions{err: errors.New("cannot decode")}}
	if _, ok, err := offer(t, rep, http.MethodGet, song(), "audio/x-snapcast-tcp"); ok || err == nil || !strings.Contains(err.Error(), "cannot decode") {
		t.Errorf("not ok and the daemon's error expected: %v %v", ok, err)
	}
}

func TestAFixedStreamOpensNothing(t *testing.T) {
	rep, err := New([]string{"snapcast-tcp://{host}:1704/default"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.sessions != nil {
		t.Error("without {stream}, no daemon")
	}
	if body, ok, err := offer(t, rep, http.MethodGet, song(), "audio/x-snapcast-tcp"); !ok || err != nil || body != "snapcast-tcp://192.0.2.1:1704/default\n" {
		t.Errorf("%q %v %v", body, ok, err)
	}
}

func TestStreamNameIsStablePerItem(t *testing.T) {
	a, b := streamName("music/a.flac"), streamName("music/b.flac")
	if a != streamName("music/a.flac") || a == b || !strings.HasPrefix(a, "dms-") {
		t.Errorf("names %q, %q", a, b)
	}
}

func TestPortsComeFromTheTemplate(t *testing.T) {
	for _, c := range []struct {
		templates     []string
		port, control uint16
	}{
		{[]string{"snapcast-tcp://{host}:1704/{stream}?control=1705"}, 1704, 1705},
		{[]string{"snapcast-tcp://{host}:2704/{stream}"}, 2704, 2705},
		{[]string{"snapcast-ws://{host}:1780/{stream}", "snapcast-tcp://{host}:3000/{stream}?control=4000"}, 3000, 4000},
		{nil, 1704, 1705},
	} {
		if p, ctl := ports(c.templates); p != c.port || ctl != c.control {
			t.Errorf("%v: %d %d", c.templates, p, ctl)
		}
	}
}
