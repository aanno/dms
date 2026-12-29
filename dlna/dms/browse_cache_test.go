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
	opens *atomic.Int64
}

func (c browseCountingFS) Open(name string) (fs.File, error) {
	c.opens.Add(1)
	return c.FS.Open(name)
}

// eventually polls cond for up to 5 s.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("%s: not within 5 s", what)
}

// testClock is a clock the test moves, safe for the cache's refreshes.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// An entry is kept for the time to live; after it, it is still answered with at
// once while a refresh computes it again.
func TestBrowseCacheRefreshesInTheBackground(t *testing.T) {
	clock := &testClock{now: time.Unix(1000, 0)}
	c := newBrowseCache(time.Minute)
	c.now = clock.Now
	key := browseCacheKey{browseCacheChildCount, "a"}
	var calls atomic.Int32
	compute := func() (any, error) { return int(calls.Add(1)), nil }

	if v, _ := c.get(key, compute); v != 1 {
		t.Fatalf("first get = %v, want 1", v)
	}
	clock.Add(59 * time.Second)
	if v, _ := c.get(key, compute); v != 1 || calls.Load() != 1 {
		t.Fatalf("get before expiry = %v after %d computes, want the kept 1", v, calls.Load())
	}
	clock.Add(time.Second)
	if v, _ := c.get(key, compute); v != 1 {
		t.Fatalf("get at expiry = %v, want the old 1 at once", v)
	}
	eventually(t, "the refreshed value", func() bool {
		v, _ := c.get(key, compute)
		return v == 2
	})
	if n := calls.Load(); n != 2 {
		t.Fatalf("computed %d times, want 2 (one refresh)", n)
	}
	if v, _ := c.get(browseCacheKey{browseCacheHasChildren, "a"}, compute); v != 3 {
		t.Fatalf("another kind of entry = %v, want its own 3", v)
	}
}

// A refresh that finds a change expires the entries of the folders above,
// which were computed from the old value.
func TestBrowseCacheChangeExpiresTheFoldersAbove(t *testing.T) {
	clock := &testClock{now: time.Unix(1000, 0)}
	c := newBrowseCache(time.Minute)
	c.now = clock.Now
	var value atomic.Int32
	value.Store(1)
	inner := func() (any, error) { return int(value.Load()), nil }
	for _, p := range []string{".", "a", "a/b"} {
		c.get(browseCacheKey{browseCacheChildCount, p}, inner)
	}
	clock.Add(time.Minute)
	value.Store(2)
	c.get(browseCacheKey{browseCacheChildCount, "a/b"}, inner)
	eventually(t, "the refresh of a/b", func() bool {
		v, _ := c.get(browseCacheKey{browseCacheChildCount, "a/b"}, inner)
		return v == 2
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	for _, p := range []string{".", "a"} {
		if e := c.entries[browseCacheKey{browseCacheChildCount, p}]; e.expires.After(now) {
			t.Errorf("%s: still fresh after a change below", p)
		}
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
	var opens atomic.Int64
	cds := &contentDirectoryService{Server: &Server{
		FS:             browseCountingFS{os.DirFS(root), &opens},
		RootObjectPath: "./",
		NoProbe:        true,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	}}
	clock := &testClock{now: time.Unix(1000, 0)}
	cds.browseCache = newBrowseCache(time.Minute)
	cds.browseCache.now = clock.Now
	rootObject := object{Path: ".", RootObjectPath: "./"}
	objs, err := cds.readContainer(rootObject, "h", "")
	if err != nil || len(objs) != 1 {
		t.Fatalf("root: %v, %v; want one folder", objs, err)
	}
	if opens.Load() == 0 {
		t.Fatal("the first browse made no file system calls")
	}

	opens.Store(0)
	if _, err := cds.readContainer(rootObject, "h", ""); err != nil {
		t.Fatal(err)
	}
	if n := opens.Load(); n != 0 {
		t.Errorf("browsing again made %d file system calls, want 0", n)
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
	clock.Add(time.Minute)
	if n := rootChildCount(t, cds, rootObject); n != 2 {
		t.Errorf("child count at expiry = %d, want the old 2 at once", n)
	}
	// The listing's refresh used the subfolder's old child count; the
	// subfolder's refresh then expired the listing again.
	eventually(t, "the new child count", func() bool {
		return rootChildCount(t, cds, rootObject) == 3
	})
}

func rootChildCount(t *testing.T, cds *contentDirectoryService, rootObject object) int {
	t.Helper()
	objs, err := cds.readContainer(rootObject, "h", "")
	if err != nil || len(objs) != 1 {
		t.Fatalf("root: %v, %v; want one folder", objs, err)
	}
	return objs[0].(upnpav.Container).ChildCount
}
