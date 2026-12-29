package dms

import (
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/anacrolix/dms/upnpav"
	"github.com/anacrolix/ffprobe"
)

func TestEscapeObjectID(t *testing.T) {
	o := object{
		Path: "/some/file",
	}
	id := o.ID()
	if strings.ContainsAny(id, "/") {
		t.Skip("may not work with some players: object IDs contain '/'")
	}
}

func TestRootObjectID(t *testing.T) {
	if (object{Path: "/"}).ID() != "0" {
		t.FailNow()
	}
}

func TestRootParentObjectID(t *testing.T) {
	if (object{Path: "./"}).ParentID() != "-1" {
		t.FailNow()
	}
}

type mapCache map[interface{}]interface{}

func (c mapCache) Set(key, value interface{}) { c[key] = value }

func (c mapCache) Get(key interface{}) (interface{}, bool) {
	value, ok := c[key]
	return value, ok
}

// The probed resolution reaches the item's resource (it was lost to a shadowed
// variable).
func TestVideoItemHasProbedResolution(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "clip.mp4"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cds := &contentDirectoryService{Server: &Server{
		FS:             os.DirFS(dir),
		RootObjectPath: ".",
		NoTranscode:    true,
		FFProbeCache:   mapCache{},
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	}}
	fi, err := fs.Stat(cds.FS, "clip.mp4")
	if err != nil {
		t.Fatal(err)
	}
	cds.FFProbeCache.Set(ffmpegInfoCacheKey{"clip.mp4", fi.ModTime().UnixNano()}, &ffprobe.Info{
		Format: map[string]interface{}{},
		Streams: []map[string]interface{}{
			{"codec_type": "audio"},
			{"codec_type": "video", "width": 1920.0, "height": 1080.0},
		},
	})
	obj, err := cds.cdsObjectToUpnpavObject(object{"clip.mp4", "."}, fi, "dms.test", "")
	if err != nil {
		t.Fatal(err)
	}
	item, ok := obj.(upnpav.Item)
	if !ok {
		t.Fatalf("expected an item, got %T", obj)
	}
	if got := item.Res[0].Resolution; got != "1920x1080" {
		t.Errorf("resolution %q, want 1920x1080", got)
	}
}

// countingFFProbeCache reports every file as probed and counts the lookups.
type countingFFProbeCache struct{ gets *atomic.Int64 }

func (countingFFProbeCache) Set(interface{}, interface{}) {}

func (c countingFFProbeCache) Get(interface{}) (interface{}, bool) {
	c.gets.Add(1)
	return (*ffprobe.Info)(nil), true
}

func TestBrowseProbesOnlyThePage(t *testing.T) {
	root := t.TempDir()
	for i := range 100 {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("%03d.flac", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var gets atomic.Int64
	cds := &contentDirectoryService{Server: &Server{
		FS:             os.DirFS(root),
		RootObjectPath: "./",
		FFProbeCache:   countingFFProbeCache{&gets},
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	}}
	args := `<u:Browse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1">` +
		`<ObjectID>0</ObjectID><BrowseFlag>BrowseDirectChildren</BrowseFlag>` +
		`<Filter>*</Filter><StartingIndex>10</StartingIndex><RequestedCount>10</RequestedCount>` +
		`</u:Browse>`
	resp, err := cds.Handle("Browse", []byte(args), httptest.NewRequest("POST", "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]string)
	for _, arg := range resp {
		got[arg[0]] = arg[1]
	}
	if got["NumberReturned"] != "10" || got["TotalMatches"] != "100" {
		t.Errorf("NumberReturned %s, TotalMatches %s; want 10 of 100", got["NumberReturned"], got["TotalMatches"])
	}
	if !strings.Contains(got["Result"], "010.flac") || strings.Contains(got["Result"], "020.flac") {
		t.Errorf("the page isn't items 10 to 19: %s", got["Result"])
	}
	if n := gets.Load(); n != 10 {
		t.Errorf("%d probe lookups, want 10 (the page)", n)
	}
}
