package dms

import (
	"io/fs"
	"path"
	"sync"
	"time"
)

// browseCache keeps what browsing a folder computes from the file system: its
// entries of interest, its child count, and whether it has anything playable. A
// control point that pages through a folder, or comes back to it, then costs no
// file system calls.
//
// An entry is fresh for the cache's time to live. After that it is still
// answered with, at once, while it is computed again in the background: only
// the first request for an entry waits for the file system. Changes in the
// folders show once a refresh after the time to live has finished.
//
// Requests for an entry that is being computed for the first time wait for it
// instead of computing it again, so a control point that gives up on a slow
// folder and asks again gets the first request's result.
type browseCache struct {
	ttl time.Duration
	// Entries unused for this long are removed (when the cache is pruned).
	unusedFor time.Duration
	now       func() time.Time
	// Limits the refreshes running at once: when a folder of folders expires,
	// its subfolders' entries expire with it.
	refreshSlots chan struct{}

	mu         sync.Mutex
	entries    map[browseCacheKey]*browseCacheEntry
	lastPruned time.Time
}

type browseCacheKind int

const (
	browseCacheListing browseCacheKind = iota
	browseCacheChildCount
	browseCacheHasChildren
)

type browseCacheKey struct {
	kind browseCacheKind
	path string
}

// A computed value. value and err are not changed once done is closed; a
// refresh replaces the entry.
type browseCacheEntry struct {
	done  chan struct{} // closed once value and err are set
	value any
	err   error
	// Guarded by browseCache.mu once done is closed.
	expires    time.Time
	lastUsed   time.Time
	refreshing bool
}

// browseCacheRefreshes is the number of refreshes that run at once.
const browseCacheRefreshes = 4

func newBrowseCache(ttl time.Duration) *browseCache {
	return &browseCache{
		ttl:          ttl,
		unusedFor:    max(10*ttl, time.Hour),
		now:          time.Now,
		refreshSlots: make(chan struct{}, browseCacheRefreshes),
		entries:      make(map[browseCacheKey]*browseCacheEntry),
	}
}

// get returns the value for key. A missing one is computed with compute, and
// waited for; an expired one is returned, and computed again in the background.
// Errors are cached too: a folder that can't be read stays so until a refresh.
// A nil cache computes every time.
func (c *browseCache) get(key browseCacheKey, compute func() (any, error)) (any, error) {
	if c == nil {
		return compute()
	}
	c.mu.Lock()
	now := c.now()
	c.pruneLocked(now)
	if e, ok := c.entries[key]; ok {
		e.lastUsed = now
		select {
		case <-e.done:
			if !now.Before(e.expires) && !e.refreshing {
				e.refreshing = true
				go c.refresh(key, e, compute)
			}
			c.mu.Unlock()
			return e.value, e.err
		default:
			// Being computed for the first time: wait for it.
			c.mu.Unlock()
			<-e.done
			return e.value, e.err
		}
	}
	e := &browseCacheEntry{done: make(chan struct{}), lastUsed: now}
	c.entries[key] = e
	c.mu.Unlock()

	e.value, e.err = compute()
	e.expires = c.now().Add(c.ttl)
	close(e.done)
	return e.value, e.err
}

// refresh computes old's value again and replaces it.
func (c *browseCache) refresh(key browseCacheKey, old *browseCacheEntry, compute func() (any, error)) {
	c.refreshSlots <- struct{}{}
	value, err := compute()
	<-c.refreshSlots

	e := &browseCacheEntry{done: make(chan struct{}), value: value, err: err}
	close(e.done)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	e.expires = now.Add(c.ttl)
	e.lastUsed = old.lastUsed
	if c.entries[key] != old {
		return
	}
	c.entries[key] = e
	if !browseCacheSame(old, e) {
		c.expireAboveLocked(key.path, now)
	}
}

// expireAboveLocked expires the entries of folderPath and of the folders above
// it, which are computed from it. Their refreshes may have used its old value
// (an expired entry answers at once); the next ones use the new.
func (c *browseCache) expireAboveLocked(folderPath string, now time.Time) {
	for {
		for kind := browseCacheListing; kind <= browseCacheHasChildren; kind++ {
			e, ok := c.entries[browseCacheKey{kind, folderPath}]
			if !ok {
				continue
			}
			select {
			case <-e.done:
				if e.expires.After(now) {
					e.expires = now
				}
			default:
				// Being computed for the first time: it reads the new value.
			}
		}
		if folderPath == "." || folderPath == "/" || folderPath == "" {
			return
		}
		folderPath = path.Dir(folderPath)
	}
}

// browseCacheSame tells whether a refresh found what the entry had.
func browseCacheSame(a, b *browseCacheEntry) bool {
	if (a.err == nil) != (b.err == nil) {
		return false
	}
	switch av := a.value.(type) {
	case []browseListingEntry:
		bv, ok := b.value.([]browseListingEntry)
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			x, y := av[i], bv[i]
			if x.childCount != y.childCount || x.info.Name() != y.info.Name() ||
				x.info.IsDir() != y.info.IsDir() || x.info.Size() != y.info.Size() ||
				!x.info.ModTime().Equal(y.info.ModTime()) {
				return false
			}
		}
		return true
	default:
		return a.value == b.value
	}
}

// pruneLocked removes the entries unused for unusedFor, at most once per time to
// live: entries of folders that are gone, or that nobody browses any more.
func (c *browseCache) pruneLocked(now time.Time) {
	if now.Sub(c.lastPruned) < c.ttl {
		return
	}
	c.lastPruned = now
	for k, e := range c.entries {
		if e.refreshing || now.Sub(e.lastUsed) < c.unusedFor {
			continue
		}
		select {
		case <-e.done:
			delete(c.entries, k)
		default:
		}
	}
}

// A folder's entry of interest, for a listing: a file, or a folder with its
// child count.
type browseListingEntry struct {
	info       fs.FileInfo
	childCount int
}
