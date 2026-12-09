package api

import (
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
	// memberScopeTTL is the bounded lifetime of an opaque member scope. Fifteen
	// minutes is long enough to open a disclosure and short enough that a stale
	// scope is refreshed rather than silently reused.
	memberScopeTTL = 15 * time.Minute
	// memberScopeMaxEntries bounds cache memory on a busy installation. The
	// oldest-expiring entry is evicted first, and an evicted scope behaves like
	// an expired one: the caller refreshes the originating list. Because a list
	// read again hands back the live token of each group it carries, the bound
	// is reached by more distinct helper groups, not by reading pages again.
	memberScopeMaxEntries = 2048
)

// memberScopeEntry is the server-local record behind an opaque member scope. It
// is a lookup token, NOT an access grant: every replay re-applies the current
// route predicate, authorization, origin scope and eligibility.
type memberScopeEntry struct {
	GroupID   string
	Variant   GroupedRouteVariant
	Filters   GroupedFilters
	Revision  string
	ExpiresAt time.Time
}

// memberScopeKey is what a member scope records apart from its expiry. Two
// issues with the same key replay the same predicate, so they share one token.
type memberScopeKey struct {
	GroupID  string
	Variant  GroupedRouteVariant
	Filters  GroupedFilters
	Revision string
}

// memberScopeCache is a bounded server-local TTL cache of member scopes. Tokens
// are 128 bits of cryptographic randomness and carry no session identifiers, so
// a leaked token reveals nothing beyond its own short-lived lookup.
type memberScopeCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	max     int
	now     func() time.Time
	entries map[string]memberScopeEntry
	// tokens holds the live token of each key. A client that reads every page
	// of a list, or reads the list again, gets the token it already holds
	// instead of a new entry that would evict the scopes of its earlier pages.
	tokens map[memberScopeKey]string
}

func newMemberScopeCache(ttl time.Duration, maxEntries int) *memberScopeCache {
	return &memberScopeCache{
		ttl:     ttl,
		max:     maxEntries,
		now:     time.Now,
		entries: make(map[string]memberScopeEntry),
		tokens:  make(map[memberScopeKey]string),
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

// issue records a scope for one group and returns its opaque token. When a
// live scope already records the same group, route, filters and revision, issue
// returns that token and restarts its lifetime, as a fresh issue would: the
// record is identical, and every replay re-applies the route predicate anyway.
func (c *memberScopeCache) issue(groupID string, variant GroupedRouteVariant, filters GroupedFilters, revision string) (string, error) {
	key := memberScopeKey{GroupID: groupID, Variant: variant, Filters: filters, Revision: revision}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.evictExpiredLocked(now)
	if token, ok := c.tokens[key]; ok {
		entry := c.entries[token]
		entry.ExpiresAt = now.Add(c.ttl)
		c.entries[token] = entry
		return token, nil
	}
	token, err := randomMemberScopeToken()
	if err != nil {
		return "", err
	}
	if c.max > 0 && len(c.entries) >= c.max {
		c.evictOldestLocked()
	}
	c.entries[token] = memberScopeEntry{
		GroupID:   groupID,
		Variant:   variant,
		Filters:   filters,
		Revision:  revision,
		ExpiresAt: now.Add(c.ttl),
	}
	c.tokens[key] = token
	return token, nil
}

// deleteLocked removes one token and its key index.
func (c *memberScopeCache) deleteLocked(token string, entry memberScopeEntry) {
	delete(c.entries, token)
	key := memberScopeKey{GroupID: entry.GroupID, Variant: entry.Variant, Filters: entry.Filters, Revision: entry.Revision}
	if c.tokens[key] == token {
		delete(c.tokens, key)
	}
}

// lookup returns the live record for a token, or false when the token is
// unknown or expired. An expired entry is removed so the cache does not grow
// without bound.
func (c *memberScopeCache) lookup(token string) (memberScopeEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[token]
	if !ok {
		return memberScopeEntry{}, false
	}
	if !c.now().Before(entry.ExpiresAt) {
		c.deleteLocked(token, entry)
		return memberScopeEntry{}, false
	}
	return entry, true
}

func (c *memberScopeCache) evictExpiredLocked(now time.Time) {
	for token, entry := range c.entries {
		if !now.Before(entry.ExpiresAt) {
			c.deleteLocked(token, entry)
		}
	}
}

func (c *memberScopeCache) evictOldestLocked() {
	var oldestToken string
	var oldest time.Time
	first := true
	for token, entry := range c.entries {
		if first || entry.ExpiresAt.Before(oldest) {
			oldestToken, oldest, first = token, entry.ExpiresAt, false
		}
	}
	if !first {
		c.deleteLocked(oldestToken, c.entries[oldestToken])
	}
}

// issueMemberScope satisfies the grouping issuer seam with the server's cache
// and the process browsing revision.
func (s *Server) issueMemberScope(groupID string, variant GroupedRouteVariant, filters GroupedFilters) (string, error) {
	return s.memberScopes.issue(groupID, variant, filters, s.groupedRevision)
}

// lookupMemberScope returns the live member scope record for a token.
func (s *Server) lookupMemberScope(token string) (memberScopeEntry, bool) {
	if s.memberScopes == nil {
		return memberScopeEntry{}, false
	}
	return s.memberScopes.lookup(token)
}
