package push

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/schema"
)

// AddedMessagesText says how many messages an update adds that the published
// version lacks although they were typed before it was published. A dry run and
// a question say it before the update, a result says it after.
func AddedMessagesText(messages int, published bool) []string {
	switch {
	case published && messages == 1:
		return []string{"1 message was added to the online version.", "you typed it while Claude was still working."}
	case published:
		return []string{fmt.Sprintf("%d messages were added to the online version.", messages), "you typed them while Claude was still working."}
	case messages == 1:
		return []string{"publishing again will add 1 message that isn't in the online version yet.", "you typed it while Claude was still working."}
	}
	return []string{fmt.Sprintf("publishing again will add %d messages that aren't in the online version yet.", messages), "you typed them while Claude was still working."}
}

// AddedMessagesFunc counts what an update of the named sessions adds.
type AddedMessagesFunc func(sessionIDs []string) int

// AddedMessagesReader is what the store knows about a published session and how
// it was read.
type AddedMessagesReader interface {
	RereadPublications(ctx context.Context, origin, owner string, harness ingest.Harness, sessionIDs []string) (map[string]store.RereadPublication, error)
	ReadingBefore(ctx context.Context, sessionID string, atMs int64) (*store.TranscriptReading, error)
	LookupSessionLocation(ctx context.Context, sessionID ingest.SessionID) (hostSlug string, parentID string, err error)
	ListEntries(ctx context.Context, sessionID ingest.SessionID) ([]schema.SessionEntry, error)
}

var _ AddedMessagesReader = (*store.Store)(nil)

// AddedMessages finds the messages a published session lacks because an earlier
// build didn't read them. The receipt doesn't say what was published, so they
// are worked out from the last reading before the session was published. A
// session it can't be sure about has none.
type AddedMessages struct {
	// known holds the answers by publication and reading. The dashboard asks
	// for every session each time it is opened.
	known sync.Map
}

type addedMessagesKey struct {
	session     string
	publication store.RereadPublication
}

// Count returns how many messages of the person an update adds, for each named
// session where it adds any. The messages typed to a subagent can be another
// agent's, so a session with a parent has none.
func (a *AddedMessages) Count(ctx context.Context, reader AddedMessagesReader, account *auth.Credentials, outputDir string, sessionIDs []string) map[string]int {
	return a.count(ctx, reader, account, outputDir, sessionIDs, false)
}

// CountWithSubagents is Count for a reader that doesn't say who typed the
// messages.
func (a *AddedMessages) CountWithSubagents(ctx context.Context, reader AddedMessagesReader, account *auth.Credentials, outputDir string, sessionIDs []string) map[string]int {
	return a.count(ctx, reader, account, outputDir, sessionIDs, true)
}

func (a *AddedMessages) count(ctx context.Context, reader AddedMessagesReader, account *auth.Credentials, outputDir string, sessionIDs []string, subagents bool) map[string]int {
	counts := make(map[string]int)
	if account == nil {
		return counts
	}
	publications, err := reader.RereadPublications(ctx, account.VillageURL, account.UserID, ingest.HarnessClaudeCode, sessionIDs)
	if err != nil {
		slog.DebugContext(ctx, "count the messages an update adds", "error", err)
		return counts
	}
	for id, publication := range publications {
		if publication.Subagent && !subagents || !ingest.ClaudeReadsTypedPrompts(publication.IndexerVersion, publication.IndexFormat) {
			continue
		}
		key := addedMessagesKey{session: id, publication: publication}
		known, ok := a.known.Load(key)
		if !ok {
			added, err := countAddedMessages(ctx, reader, outputDir, id, publication)
			if err != nil {
				slog.DebugContext(ctx, "count the messages an update adds", "session_id", id, "error", err)
				continue
			}
			known = added
			a.known.Store(key, known)
		}
		if added, _ := known.(int); added > 0 {
			counts[id] = added
		}
	}
	return counts
}

// countAddedMessages counts the typed prompts that were in the transcript when
// it was read for its publication, by a build that didn't show them. Two things
// have to agree on each prompt: its place among the entries that reading had,
// and its time before that harvest began. A prompt after both was typed later
// and is no missing one. If they disagree on any, the count is 0.
func countAddedMessages(ctx context.Context, reader AddedMessagesReader, outputDir, id string, publication store.RereadPublication) (int, error) {
	published, err := reader.ReadingBefore(ctx, id, publication.PublishedMs)
	if err != nil || published == nil || ingest.ClaudeReadsTypedPrompts(published.IndexerVersion, published.IndexFormat) {
		return 0, err
	}
	host, parent, err := reader.LookupSessionLocation(ctx, ingest.SessionID(id))
	if err != nil {
		return 0, err
	}
	name := id + defaults.TranscriptPrefix + string(ingest.SourceFormatJSONL)
	transcript, err := os.ReadFile(filepath.Join(ingest.SessionDir(outputDir, host, id, parent), name))
	if err != nil {
		return 0, err
	}
	prompts := ingest.ClaudeTypedPrompts(transcript)
	if len(prompts) == 0 {
		return 0, nil
	}
	entries, err := reader.ListEntries(ctx, ingest.SessionID(id))
	if err != nil {
		return 0, err
	}
	places := make(map[ingest.ClaudeTypedPrompt][]int)
	for place, entry := range entries {
		if entry.Depth == 0 && entry.Role == schema.RoleUser && entry.TimestampMs != nil && entry.RawByteLength != nil {
			key := ingest.ClaudeTypedPrompt{TimestampMs: *entry.TimestampMs, RawByteLength: *entry.RawByteLength}
			places[key] = append(places[key], place)
		}
	}
	added := 0
	for _, prompt := range prompts {
		if len(places[prompt]) == 0 {
			return 0, nil
		}
		place := places[prompt][0]
		places[prompt] = places[prompt][1:]
		read := place < published.Entries
		if read != (prompt.TimestampMs < published.HarvestStartedMs) {
			return 0, nil
		}
		if read {
			added++
		}
	}
	return added, nil
}
