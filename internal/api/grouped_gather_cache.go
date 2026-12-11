package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

const (
	// groupedGatherTTL is how long one gathered candidate set answers the later
	// pages of a grouped list read. The store revision does not move for every
	// value a gather reads (metrics, titles and teammates change without it),
	// so the lifetime bounds how old a later page's rows can be. A client reads
	// every page of a list in well under this time: BenchmarkGroupedListRead
	// reads all 80 pages of a 2,000-session list in about 70 ms.
	groupedGatherTTL = 30 * time.Second
	// groupedGatherMaxEntries bounds how many candidate sets the server holds.
	// One set holds every candidate of one route and filter set, so its size
	// grows with the library: BenchmarkGroupedListRead measures the heap one
	// held candidate costs, about 875 bytes on the sync route and 590 on the
	// sessions route for sessions without title text, so a 2,000-session sync
	// set holds about 1.7 MiB and the cap about 7 MiB. Long titles add their
	// length to each candidate. Each read of a different route, project or search within
	// the lifetime uses one entry, and an entry is dropped when its lifetime
	// ends, so the cap bounds a burst rather than a steady state.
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
// builders copy candidates into their own slices. Every path that drops an
// entry removes it with slices.Delete, which clears the vacated slots, so a
// dropped set is not kept reachable by the entries' backing array.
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
	if i := slices.IndexFunc(c.entries, func(entry groupedGatherEntry) bool { return entry.key == key }); i >= 0 {
		c.entries = slices.Delete(c.entries, i, i+1)
	}
	if c.max > 0 && len(c.entries) >= c.max {
		c.entries = slices.Delete(c.entries, 0, len(c.entries)-c.max+1)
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
	c.entries = slices.Delete(c.entries, 0, live)
}

// groupedListCandidates returns the candidate set one grouped list page
// partitions, and the store revision the page carries. This is the one place
// the rule for a grouped list page's revision is decided.
//
// A write that changes which sessions a grouped list holds, how they group or
// how they are ordered advances the store revision inside its own transaction
// (store triggers). Every gather reads the revision before and after it, so
// when the two reads agree, no such write landed during the gather and the set
// is the store at that revision. Only such a set is cached, under that
// revision: a set gathered across a write is never reused, because a later page
// that read the revision before the write would otherwise reuse rows from after
// it under the older revision. Displayed values the revision does not track
// (metrics, titles, previews, teammates) can change without it, and
// groupedGatherTTL bounds how old a cached set's values can be.
//
// A client keeps the pages of one read only while every page carries its first
// page's revision, and it asks for each page after the previous one answered.
// The first page and a later page then bound their rows from opposite sides:
//
//   - Page 1 always gathers, and carries the revision read BEFORE its gather,
//     so its revision is never newer than the state its rows show. A write
//     that lands during the gather shows as a newer revision on every later
//     page, and the client restarts. Read after the gather, the post-write
//     revision would label pre-write rows, and the change would go unseen.
//   - A later page carries a revision never older than the state its rows show.
//     It reuses a cached set for the same filters at the revision it reads
//     first, while the set is younger than groupedGatherTTL, and carries that
//     revision: the set is the store at it. Otherwise it gathers afresh and
//     carries the revision read AFTER its gather, so a write that lands during
//     that gather gives it a newer revision than page 1's.
//
// When a later page carries page 1's revision, both bounds meet, and every page
// shows the store at that one revision. A client that asked for a later page
// before page 1 answered would get no such guarantee. A full read at one
// revision gathers once instead of once per page.
func (s *Server) groupedListCandidates(ctx context.Context, filters GroupedFilters, page int) ([]GroupedCandidate, string, error) {
	source, ok := s.groupedSource(filters.Variant)
	if !ok {
		return nil, "", fmt.Errorf("api.Server.groupedListCandidates: route %s: %w", filters.Variant, errGroupedSourceUnregistered)
	}
	before, err := s.groupedPageRevision(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("api.Server.groupedListCandidates: read the store revision before the %s gather: %w", filters.Variant, err)
	}
	key := groupedGatherKey{Filters: filters, Revision: before}
	if page > 1 {
		if candidates, hit := s.groupedGathers.lookup(key); hit {
			return candidates, before, nil
		}
	}
	candidates, err := source.Gather(ctx, filters)
	if err != nil {
		return nil, "", err
	}
	after, err := s.groupedPageRevision(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("api.Server.groupedListCandidates: read the store revision after the %s gather of page %d: %w", filters.Variant, page, err)
	}
	if after == before {
		s.groupedGathers.store(key, candidates)
	}
	if page == 1 {
		return candidates, before, nil
	}
	return candidates, after, nil
}
