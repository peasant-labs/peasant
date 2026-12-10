package api

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	// groupedGatherTTL is how long one gathered candidate set answers the later
	// pages of a grouped list read. The store revision does not move for every
	// value a gather reads (metrics, titles and teammates change without it),
	// so the lifetime bounds how old a later page's rows can be. A client reads
	// every page of a list in well under this time.
	groupedGatherTTL = 30 * time.Second
	// groupedGatherMaxEntries bounds how many candidate sets the server holds.
	// One set holds every candidate of one route and filter set, so its size
	// grows with the library: measured at about 920 bytes per candidate on the
	// sync route and 620 on the sessions route, so about 1.8 MiB for a
	// 2,000-session sync set. Each read of a different route, project or search
	// within the lifetime uses one entry, and an entry is dropped when its
	// lifetime ends, so the cap bounds a burst rather than a steady state.
	groupedGatherMaxEntries = 4
)

// errGroupedSourceUnregistered reports a grouped read for a route variant that
// has no registered source.
var errGroupedSourceUnregistered = errors.New("no grouped source is registered for the route")

// groupedGatherKey is what a cached candidate set is valid for: the originating
// route's filters, which carry the route variant, and the store revision read
// before the gather. Entries are matched on the whole key value, so a filter
// field added later is part of the key without any change here.
type groupedGatherKey struct {
	Filters  GroupedFilters
	Revision string
}

type groupedGatherEntry struct {
	key        groupedGatherKey
	candidates []GroupedCandidate
	expiresAt  time.Time
}

// groupedGatherCache holds the candidate sets of recent grouped list reads, so
// the later pages of one read partition the set its first page gathered. The
// cached slices are shared between requests and are only read: the grouped
// builders copy candidates into their own slices.
type groupedGatherCache struct {
	mu  sync.Mutex
	ttl time.Duration
	max int
	now func() time.Time
	// entries is ordered from the oldest gather to the newest. Every entry has
	// the same lifetime, so the first entry is also the first to expire.
	entries []groupedGatherEntry
}

func newGroupedGatherCache(ttl time.Duration, maxEntries int) *groupedGatherCache {
	return &groupedGatherCache{ttl: ttl, max: maxEntries, now: time.Now}
}

// lookup returns the live candidate set for key. A lookup does not extend the
// set's lifetime, so a set is never older than the TTL.
func (c *groupedGatherCache) lookup(key groupedGatherKey) ([]GroupedCandidate, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropExpiredLocked(c.now())
	for _, entry := range c.entries {
		if entry.key == key {
			return entry.candidates, true
		}
	}
	return nil, false
}

// store records the candidate set gathered for key, replacing an older set for
// the same key and dropping the oldest set when the cache is full.
func (c *groupedGatherCache) store(key groupedGatherKey, candidates []GroupedCandidate) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.dropExpiredLocked(now)
	for i, entry := range c.entries {
		if entry.key == key {
			c.entries = append(c.entries[:i], c.entries[i+1:]...)
			break
		}
	}
	if c.max > 0 && len(c.entries) >= c.max {
		c.entries = c.entries[1:]
	}
	c.entries = append(c.entries, groupedGatherEntry{key: key, candidates: candidates, expiresAt: now.Add(c.ttl)})
	// Drop the set when its lifetime ends even if no grouped read follows, so
	// a library-sized slice is not held until the next read.
	time.AfterFunc(c.ttl, c.dropExpired)
}

func (c *groupedGatherCache) dropExpired() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropExpiredLocked(c.now())
}

func (c *groupedGatherCache) dropExpiredLocked(now time.Time) {
	live := 0
	for live < len(c.entries) && !now.Before(c.entries[live].expiresAt) {
		live++
	}
	if live > 0 {
		c.entries = append([]groupedGatherEntry(nil), c.entries[live:]...)
	}
}

// groupedListCandidates returns the candidate set one grouped list page
// partitions, and the store revision the page carries.
//
// The revision is read BEFORE the gather. A write that lands during the gather
// then shows as a newer revision on the next page, so a client that compares
// each page's revision with its first page's restarts; read after the gather,
// it would label pre-write rows with the post-write revision, and the change
// would go unseen.
//
// Page 1 always gathers, and stores the set for the later pages of the same
// read. A later page reuses that set while the store revision is unchanged
// and the set is younger than groupedGatherTTL, and gathers afresh otherwise,
// so a full read at one revision gathers once instead of once per page.
func (s *Server) groupedListCandidates(ctx context.Context, filters GroupedFilters, page int) ([]GroupedCandidate, string, error) {
	source, ok := s.groupedSource(filters.Variant)
	if !ok {
		return nil, "", fmt.Errorf("api.Server.groupedListCandidates: route %s: %w", filters.Variant, errGroupedSourceUnregistered)
	}
	revision, err := s.groupedPageRevision(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("api.Server.groupedListCandidates: read the store revision before the %s gather: %w", filters.Variant, err)
	}
	key := groupedGatherKey{Filters: filters, Revision: revision}
	if page > 1 {
		if candidates, hit := s.groupedGathers.lookup(key); hit {
			return candidates, revision, nil
		}
	}
	candidates, err := source.Gather(ctx, filters)
	if err != nil {
		return nil, "", err
	}
	s.groupedGathers.store(key, candidates)
	return candidates, revision, nil
}
