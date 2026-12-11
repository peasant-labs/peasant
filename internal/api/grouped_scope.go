package api

import (
	"container/list"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"github.com/peasant-labs/schema"
)

const (
	// groupedMembersDefaultPageSize bounds one member page when the caller omits
	// perPage. It is the schema-owned 25-row page size, so the chooser and the
	// list page use the same units.
	groupedMembersDefaultPageSize = schema.PageSize25
	// memberScopeTTL is how long a member scope stays live after the last list
	// read that rendered its group. A read that renders the group again hands
	// back the same scope and restarts the fifteen minutes, so a client that
	// keeps reading the list keeps its scopes, and a scope that no read has
	// rendered for fifteen minutes is dropped and the client refreshes.
	memberScopeTTL = 15 * time.Minute
	// memberScopeMaxEntries bounds cache memory: BenchmarkMemberScopeIssue
	// measures about 520 to 630 bytes per entry, so a full cache holds about
	// 1 to 1.25 MiB. A read reuses the live scope of every group it renders
	// again, so the cache holds one entry per distinct replay record (group,
	// originating filters, browsing revision) rendered in the last fifteen
	// minutes, however often the list is re-read.
	// When more records than this are live at once, the least recently
	// rendered is evicted, and expanding its group answers 409
	// group_scope_expired until the client reads the list again.
	memberScopeMaxEntries = 2048
)

// memberScopeRecord is the whole replay record behind a member scope: the group,
// the originating route's filters (which carry the route variant), and the
// browsing revision the scope was issued under. The member route replays
// exactly these values. The cache indexes live scopes by the record value
// itself, so every field, including one added later, is part of the reuse key:
// two reads share a scope only when everything the member route would replay
// is equal.
type memberScopeRecord struct {
	GroupID string
	Filters GroupedFilters
	// BrowsingRevision is the server's browsing revision when the scope was
	// issued, not the store revision a grouped page carries: a store write
	// leaves it unchanged, so a list re-read after a write still hands back
	// the live scopes it rendered before.
	BrowsingRevision string
}

// memberScopeEntry is one live member scope. It is a lookup token, NOT an
// access grant: every replay re-applies the current route predicate,
// authorization, origin scope and eligibility.
type memberScopeEntry struct {
	record    memberScopeRecord
	token     string
	expiresAt time.Time
}

// memberScopeCache is a bounded server-local cache of member scopes. Tokens are
// 128 bits of cryptographic randomness and carry no session identifiers, so a
// leaked token reveals nothing beyond its own short-lived lookup.
type memberScopeCache struct {
	mu       sync.Mutex
	ttl      time.Duration
	max      int
	now      func() time.Time
	byToken  map[string]*list.Element
	byRecord map[memberScopeRecord]*list.Element
	// recency holds every entry from the most recently rendered (front) to the
	// least (back). Issuing sets an entry's expiry to now plus the TTL and moves
	// it to the front, so the back is also the entry that expires first, and
	// both expiry and eviction take entries from the back in constant time.
	recency *list.List
}

func newMemberScopeCache(ttl time.Duration, maxEntries int) *memberScopeCache {
	return &memberScopeCache{
		ttl:      ttl,
		max:      maxEntries,
		now:      time.Now,
		byToken:  make(map[string]*list.Element),
		byRecord: make(map[memberScopeRecord]*list.Element),
		recency:  list.New(),
	}
}

// randomMemberScopeToken returns 128 bits of cryptographic randomness as hex.
func randomMemberScopeToken() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("api.randomMemberScopeToken: read randomness for a grouped member scope while a grouped list was being served: %w; the scope was not issued, so the helper group cannot be expanded; retry the grouped list", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

// issue returns the live scope for record, or records a new one. A live scope
// is handed back unchanged and its lifetime restarts, so re-reading a list
// costs no new entries.
func (c *memberScopeCache) issue(record memberScopeRecord) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.evictExpiredLocked(now)
	if elem, ok := c.byRecord[record]; ok {
		entry := elem.Value.(*memberScopeEntry)
		entry.expiresAt = now.Add(c.ttl)
		c.recency.MoveToFront(elem)
		return entry.token, nil
	}
	token, err := randomMemberScopeToken()
	if err != nil {
		return "", err
	}
	if c.max > 0 && c.recency.Len() >= c.max {
		c.removeLocked(c.recency.Back())
	}
	elem := c.recency.PushFront(&memberScopeEntry{record: record, token: token, expiresAt: now.Add(c.ttl)})
	c.byToken[token] = elem
	c.byRecord[record] = elem
	return token, nil
}

// lookup returns the record behind a live token, or false when the token is
// unknown or expired. Looking a scope up does not extend it: only a list read
// that renders the group again does.
func (c *memberScopeCache) lookup(token string) (memberScopeRecord, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.byToken[token]
	if !ok {
		return memberScopeRecord{}, false
	}
	entry := elem.Value.(*memberScopeEntry)
	if !c.now().Before(entry.expiresAt) {
		c.removeLocked(elem)
		return memberScopeRecord{}, false
	}
	return entry.record, true
}

// len reports how many scopes the cache holds, expired ones included until
// the next issue drops them.
func (c *memberScopeCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.recency.Len()
}

func (c *memberScopeCache) evictExpiredLocked(now time.Time) {
	for back := c.recency.Back(); back != nil; back = c.recency.Back() {
		if now.Before(back.Value.(*memberScopeEntry).expiresAt) {
			return
		}
		c.removeLocked(back)
	}
}

func (c *memberScopeCache) removeLocked(elem *list.Element) {
	entry := c.recency.Remove(elem).(*memberScopeEntry)
	delete(c.byToken, entry.token)
	delete(c.byRecord, entry.record)
}

// issueMemberScope satisfies the grouping issuer seam with the server's cache
// and the process browsing revision.
func (s *Server) issueMemberScope(groupID string, filters GroupedFilters) (string, error) {
	return s.memberScopes.issue(memberScopeRecord{GroupID: groupID, Filters: filters, BrowsingRevision: s.groupedRevision})
}

// lookupMemberScope returns the live member scope record for a token.
func (s *Server) lookupMemberScope(token string) (memberScopeRecord, bool) {
	if s.memberScopes == nil {
		return memberScopeRecord{}, false
	}
	return s.memberScopes.lookup(token)
}
