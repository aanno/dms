package dms

import (
	"io/fs"
	"sync"
	"time"
)

// browseCache keeps, for a while, what browsing a folder computes from the file
// system: its entries of interest, its child count, and whether it has anything
// playable. A control point that pages through a folder, or comes back to it,
// then costs no file system calls until the entries expire. Changes in the
// folders show once they have.
//
// Requests for an entry that is being computed wait for it instead of computing
// it again, so a control point that gives up on a slow folder and asks again gets
// the first request's result.
type browseCache struct {
	ttl     time.Duration
	mu      sync.Mutex
	entries map[browseCacheKey]*browseCacheEntry
	now     func() time.Time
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

type browseCacheEntry struct {
	done    chan struct{} // closed once value and err are set
	value   any
	err     error
	expires time.Time
}

// browseCachePruneAt is the number of entries at which expired ones are removed.
const browseCachePruneAt = 4096

func newBrowseCache(ttl time.Duration) *browseCache {
	return &browseCache{
		ttl:     ttl,
		entries: make(map[browseCacheKey]*browseCacheEntry),
		now:     time.Now,
	}
}

// get returns the value for key, computing it with compute if it is missing or
// expired. Errors are cached too: a folder that can't be read stays so until the
// entry expires. A nil cache computes every time.
func (c *browseCache) get(key browseCacheKey, compute func() (any, error)) (any, error) {
	if c == nil {
		return compute()
	}
	c.mu.Lock()
	now := c.now()
	if e, ok := c.entries[key]; ok {
		select {
		case <-e.done:
			if now.Before(e.expires) {
				c.mu.Unlock()
				return e.value, e.err
			}
		default:
			// Being computed: wait for it.
			c.mu.Unlock()
			<-e.done
			return e.value, e.err
		}
	}
	if len(c.entries) >= browseCachePruneAt {
		for k, e := range c.entries {
			select {
			case <-e.done:
				if !now.Before(e.expires) {
					delete(c.entries, k)
				}
			default:
			}
		}
	}
	e := &browseCacheEntry{done: make(chan struct{})}
	c.entries[key] = e
	c.mu.Unlock()

	e.value, e.err = compute()
	e.expires = c.now().Add(c.ttl)
	close(e.done)
	return e.value, e.err
}

// A folder's entry of interest, for a listing: a file, or a folder with its
// child count.
type browseListingEntry struct {
	info       fs.FileInfo
	childCount int
}
