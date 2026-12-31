package ingest

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/peasant-labs/peasant/internal/sessionorigin"
)

// ClaudeTeammateIdentity names one Claude teammate. Claude does not record which
// child session belongs to which parent, so discovery mines the team and agent
// name from the transcripts and pairs the two sides itself.
type ClaudeTeammateIdentity struct {
	Team string
	Name string
}

// ClaudeEvidenceScope says which facts a cached transcript record carries. A
// root transcript is mined for teammate identity, spawns, and display hints.
// Both scopes carry full structural identity proof; the scope still prevents
// reusing a child row as a root after a layout change.
type ClaudeEvidenceScope string

const (
	// ClaudeEvidenceScopeRoot marks a record mined from a root transcript.
	ClaudeEvidenceScopeRoot ClaudeEvidenceScope = "root"
	// ClaudeEvidenceScopeSubagent marks a record mined from a subagent transcript.
	ClaudeEvidenceScopeSubagent ClaudeEvidenceScope = "subagent"
)

// String returns the stored form of the scope.
func (s ClaudeEvidenceScope) String() string { return string(s) }

// IsValid reports whether the scope is one this build knows.
func (s ClaudeEvidenceScope) IsValid() bool {
	switch s {
	case ClaudeEvidenceScopeRoot, ClaudeEvidenceScopeSubagent:
		return true
	default:
		return false
	}
}

// ClaudeTranscriptEvidence is everything Claude discovery derives from the
// CONTENT of one transcript file. Reading that content costs a full file read
// and a JSON parse of every line, so the result is cached against the size and
// the modification time of the file that produced it.
type ClaudeTranscriptEvidence struct {
	ProofVersion     int
	Records          []ClaudeIdentityRecord
	NativeAgentID    string
	NativeAgentValid bool
	ContentDigest    string
	// SessionIDs is the sorted set of session ids the transcript names.
	SessionIDs []string
	// SpawnAgentIDs is the sorted set of non-empty correlated spawn agent ids.
	SpawnAgentIDs []string
	// LegacyAgentProof is true when every record names NativeAgentID and none
	// carries an explicit sidechain flag. It is meaningful only together with
	// that recorded agent id.
	LegacyAgentProof bool
	// ContradictorySidechain is true when any record explicitly says it is not
	// a sidechain.
	ContradictorySidechain bool
	// Chain is the deduplicated structural coordinate list a lineage proof
	// reads. It is empty for a subagent row: that row is the child, never the
	// owner snapshot or the layout-parent artifact. Nil means the chain was
	// not loaded; an empty slice means it was loaded and holds no links.
	Chain                 []ClaudeIdentityChainLink
	SourcePath            ResolvedPath
	Scope                 ClaudeEvidenceScope
	ModTimeUnixNano       int64
	SizeBytes             int64
	HasConversationRecord bool
	// ControlRecordSeen marks a parsed record whose kind is a summary,
	// file-history, or recognized control record but which carries no session
	// id. It distinguishes a rotated owner transcript from an empty, blank, or
	// junk file. It is derived at mine time and never persisted.
	ControlRecordSeen bool `json:"-"`
	Identity          *ClaudeTeammateIdentity
	Spawns            []ClaudeTeammateIdentity
	Title             string
	Branch            string
	CWD               string
	// Origin is who drove the session, decided by the one rule at mine time from
	// the evidence this record was read for. Every mined record carries a menu
	// value: a root from its content, a subagent because it is a child.
	Origin sessionorigin.Origin
	// Signal names which rule step decided Origin. It is not persisted to the
	// evidence cache — only carried on the in-memory record produced by a fresh
	// mine — because nothing in production reads it back from storage; its sole
	// consumer is explanatory reporting (the origin audit harness and the
	// fixtures), which always mines fresh rather than reading a cached row.
	Signal sessionorigin.Signal
}

// Fresh reports whether this record still describes the file that info names.
// A record is fresh only when the scope, the size, and the modification time all
// agree, so any edit to a transcript makes discovery mine it again.
//
// A record mined before this build knew about origin carries the empty origin
// (the storage-layer marker described on ClaudeTranscriptEvidence.Origin). It
// is missing a field this build needs, so it is not fresh whatever its size and
// mod time. Re-mining is work discovery already does for a changed file, so the
// upgrade needs no separate pass.
//
// ProofVersion marks the schema of the structural ownership evidence. Legacy
// rows re-mine once even when their file stat is unchanged; future evidence
// additions advance this marker rather than adding field-by-field predicates.
func (e ClaudeTranscriptEvidence) Fresh(scope ClaudeEvidenceScope, info os.FileInfo) bool {
	if info == nil || e.Origin == "" || e.ProofVersion != ClaudeIdentityProofVersion {
		return false
	}
	if !scope.IsValid() || e.Scope != scope {
		return false
	}
	return e.SizeBytes == info.Size() && e.ModTimeUnixNano == info.ModTime().UnixNano()
}

// ClaudeIdentityProofVersion is stored on every cached evidence row. A row is
// fresh only when its version equals this constant exactly, so any build with
// a different version (older or newer) re-mines the row and rewrites it with
// its own version. Unchanged rows at the current version need no transcript
// read. Version 3 re-mines rows whose cached Title came from an isMeta record.
// Version 4 re-mines cached rows whose NativeAgentValid was computed before
// unmarked request-accounting records were admitted. Version 5 re-mines rows
// whose structural proof was still a per-line record list, so discovery
// rewrites them as the compact facts this build reads. Version 6 re-mines rows
// whose cached Title may have come from an isCompactSummary record. Version 7
// re-mines rows whose NativeAgentValid was refused by a non-conversation line
// that carries no isSidechain marker.
const ClaudeIdentityProofVersion = 7

// ClaudeIdentityRecord retains only native structural coordinates, never message
// text. Repeated session IDs describe the distribution and chain, not ownership.
type ClaudeIdentityRecord struct {
	SessionID    string `json:"sessionId"`
	UUID         string `json:"uuid"`
	ParentUUID   string `json:"parentUuid"`
	Type         string `json:"type"`
	Subtype      string `json:"subtype"`
	SpawnAgentID string `json:"spawnAgentId,omitempty"`
	AgentID      string `json:"agentId,omitempty"`
	Sidechain    *bool  `json:"isSidechain,omitempty"`
}

// ClaudeEvidenceCache persists mined Claude transcript evidence between
// discoveries. An unchanged transcript is then never read or parsed again.
// Implementations are best effort: a cache that fails simply makes discovery do
// the full work, which is always correct.
type ClaudeEvidenceCache interface {
	// LoadClaudeEvidence returns every cached record, keyed by source path.
	LoadClaudeEvidence(ctx context.Context) (map[ResolvedPath]ClaudeTranscriptEvidence, error)
	// SaveClaudeEvidence writes the records mined during one discovery and
	// deletes the records whose transcripts are gone.
	SaveClaudeEvidence(ctx context.Context, upserts []ClaudeTranscriptEvidence, deletes []ResolvedPath) error
	// LoadClaudeEvidenceFor is a primary-key read of the named paths. A path
	// that is not cached is absent from the map. It carries the same
	// best-effort contract as LoadClaudeEvidence: a cache that fails makes
	// discovery do the full work, which is always correct.
	LoadClaudeEvidenceFor(ctx context.Context, paths []ResolvedPath) (map[ResolvedPath]ClaudeTranscriptEvidence, error)
}

// ClaudeEvidenceReadOnly marks a cache whose evidence may be read but cannot
// be persisted during this discovery. A scoped build still refuses if its
// deferred writes are applied to such a cache.
type ClaudeEvidenceReadOnly interface {
	ClaudeEvidenceReadOnly() bool
}

// ClaudeIdentityChainReader loads the structural coordinate list for the named
// transcripts. The whole-table evidence read omits that list: only a lineage
// proof reads it, and only for the owner and layout parent of a child whose
// recorded parent is not its record owner. The second result names paths whose
// stored list this build cannot parse; the caller mines those transcripts
// again instead of trusting an empty chain.
type ClaudeIdentityChainReader interface {
	LoadClaudeIdentityChains(ctx context.Context, paths []ResolvedPath) (map[ResolvedPath][]ClaudeIdentityChainLink, []ResolvedPath, error)
}

// ClaudeEvidenceCompleteness is the optional capability a cache implements to
// say whether a whole-table load returned every stored row.
//
// LoadClaudeEvidence skips a row this build cannot parse, so a successful load
// can be a STRICT SUBSET of the store. A caller that takes its identity counts
// from the store must not read that subset as "the rows this run replaced" and
// add its own records again: every path the load did not cover would be
// double-booked. The production store implements it; an in-memory double that
// returns every record it holds is complete by construction and need not.
type ClaudeEvidenceCompleteness interface {
	// LoadClaudeEvidenceCompletely returns every cached record and reports
	// whether the load returned every stored row. A false second result still
	// returns the readable rows, so a caller can fall back to its own view.
	LoadClaudeEvidenceCompletely(ctx context.Context) (map[ResolvedPath]ClaudeTranscriptEvidence, bool, error)
	// LoadClaudeEvidenceForCompletely is the same for a named path set. A path
	// with no stored row is absent and does not make the read incomplete; a
	// stored row this build cannot parse does.
	LoadClaudeEvidenceForCompletely(ctx context.Context, paths []ResolvedPath) (map[ResolvedPath]ClaudeTranscriptEvidence, bool, error)
}

// ClaudeSpawnContributionReader is the store capability the teammate-link
// count delta uses for the STORED spawn side. It reads claude_teammate_spawns
// by transcript path, so the delta stays exact even when a transcript's
// spawns_json cannot be parsed: the derived projection, not the evidence
// column, is the stored answer. Absent, the delta cannot be exact and the link
// step refuses instead of guessing.
type ClaudeSpawnContributionReader interface {
	ClaudeTeammateSpawnsForPaths(ctx context.Context, paths []ResolvedPath) (map[ResolvedPath][]ClaudeTeammateIdentity, error)
}

// ClaudeEvidenceCaching is implemented by an adapter that can reuse mined
// transcript evidence. The adapter factory signature carries only the
// filesystem, the git resolver, and the salt, so a caller attaches the cache
// after it builds the adapter.
type ClaudeEvidenceCaching interface {
	SetClaudeEvidenceCache(cache ClaudeEvidenceCache)
}

// AttachClaudeEvidenceCache gives adapter the evidence cache when the adapter
// can use one. Adapters that mine nothing ignore the cache.
func AttachClaudeEvidenceCache(adapter SourceAdapter, cache ClaudeEvidenceCache) {
	if adapter == nil || cache == nil {
		return
	}
	if caching, ok := adapter.(ClaudeEvidenceCaching); ok {
		caching.SetClaudeEvidenceCache(cache)
	}
}

// pathUnderAnyRoot reports whether path sits inside one of the roots. Discovery
// prunes only the cached records it is responsible for, so a record left by a
// source path that this run did not walk stays in the cache.
func pathUnderAnyRoot(path ResolvedPath, roots []ResolvedPath) bool {
	candidate := filepath.Clean(path.String())
	for _, root := range roots {
		cleaned := filepath.Clean(root.String())
		if cleaned == "." || cleaned == "" {
			continue
		}
		prefix := cleaned
		if !strings.HasSuffix(prefix, string(filepath.Separator)) {
			prefix += string(filepath.Separator)
		}
		if strings.HasPrefix(candidate, prefix) {
			return true
		}
	}
	return false
}
