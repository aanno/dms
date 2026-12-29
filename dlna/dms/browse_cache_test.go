package dms

import (
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/dms/upnpav"
)

// browseCountingFS counts the calls that reach the file system (fs.Stat and
// fs.ReadDir fall back to Open).
type browseCountingFS struct {
	fs.FS
	opens *int
}

func (c browseCountingFS) Open(name string) (fs.File, error) {
	*c.opens++
	return c.FS.Open(name)
}

func TestBrowseCacheKeepsUntilExpiry(t *testing.T) {
	now := time.Unix(1000, 0)
	c := newBrowseCache(time.Minute)
	c.now = func() time.Time { return now }
	key := browseCacheKey{browseCacheChildCount, "a"}
	calls := 0
	compute := func() (any, error) { calls++; return calls, nil }

	if v, _ := c.get(key, compute); v != 1 {
		t.Fatalf("first get = %v, want 1", v)
	}
	now = now.Add(59 * time.Second)
	if v, _ := c.get(key, compute); v != 1 {
		t.Fatalf("get before expiry = %v, want the kept 1", v)
	}
	now = now.Add(time.Second)
	if v, _ := c.get(key, compute); v != 2 {
		t.Fatalf("get at expiry = %v, want a new 2", v)
	}
	if v, _ := c.get(browseCacheKey{browseCacheHasChildren, "a"}, compute); v != 3 {
		t.Fatalf("another kind of entry = %v, want its own 3", v)
	}
}

func TestBrowseCacheKeepsErrors(t *testing.T) {
	c := newBrowseCache(time.Minute)
	calls := 0
	compute := func() (any, error) { calls++; return nil, errors.New("unreadable") }
	key := browseCacheKey{browseCacheListing, "a"}
	for i := 0; i < 2; i++ {
		if _, err := c.get(key, compute); err == nil {
			t.Fatal("an error expected")
		}
	}
	if calls != 1 {
		t.Fatalf("computed %d times, want 1", calls)
	}
}

// A second request for an entry being computed waits for it.
func TestBrowseCacheComputesOnceForConcurrentRequests(t *testing.T) {
	c := newBrowseCache(time.Minute)
	var calls atomic.Int32
	release := make(chan struct{})
	compute := func() (any, error) {
		calls.Add(1)
		<-release
		return 7, nil
	}
	key := browseCacheKey{browseCacheListing, "slow"}
	var wg sync.WaitGroup
	results := make([]any, 5)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], _ = c.get(key, compute)
		}(i)
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Fatalf("computed %d times, want 1", n)
	}
	for i, v := range results {
		if v != 7 {
			t.Errorf("result %d = %v, want 7", i, v)
		}
	}
}

func TestNilBrowseCacheComputesEveryTime(t *testing.T) {
	var c *browseCache
	calls := 0
	for i := 0; i < 2; i++ {
		c.get(browseCacheKey{}, func() (any, error) { calls++; return 0, nil })
	}
	if calls != 2 {
		t.Fatalf("computed %d times, want 2", calls)
	}
}

// Browsing a folder again within the time needs no file system calls for its
// subfolders, and a change shows once the entries have expired.
func TestBrowseCacheInReadContainer(t *testing.T) {
	root := t.TempDir()
	for _, album := range []string{"artist/one", "artist/two"} {
		if err := os.MkdirAll(filepath.Join(root, album), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, album, "song.flac"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	opens := 0
	cds := &contentDirectoryService{Server: &Server{
		FS:             browseCountingFS{os.DirFS(root), &opens},
		RootObjectPath: "./",
		NoProbe:        true,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	}}
	now := time.Unix(1000, 0)
	cds.browseCache = newBrowseCache(time.Minute)
	cds.browseCache.now = func() time.Time { return now }
	rootObject := object{Path: ".", RootObjectPath: "./"}
	objs, err := cds.readContainer(rootObject, "h", "")
	if err != nil || len(objs) != 1 {
		t.Fatalf("root: %v, %v; want one folder", objs, err)
	}
	if opens == 0 {
		t.Fatal("the first browse made no file system calls")
	}

	opens = 0
	if _, err := cds.readContainer(rootObject, "h", ""); err != nil {
		t.Fatal(err)
	}
	if opens != 0 {
		t.Errorf("browsing again made %d file system calls, want 0", opens)
	}

	if err := os.Mkdir(filepath.Join(root, "artist", "three"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "artist", "three", "song.flac"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if n := rootChildCount(t, cds, rootObject); n != 2 {
		t.Errorf("child count before expiry = %d, want the kept 2", n)
	}
	now = now.Add(time.Minute)
	if n := rootChildCount(t, cds, rootObject); n != 3 {
		t.Errorf("child count after expiry = %d, want 3", n)
	}
}

func rootChildCount(t *testing.T, cds *contentDirectoryService, rootObject object) int {
	t.Helper()
	objs, err := cds.readContainer(rootObject, "h", "")
	if err != nil || len(objs) != 1 {
		t.Fatalf("root: %v, %v; want one folder", objs, err)
	}
	return objs[0].(upnpav.Container).ChildCount
}
