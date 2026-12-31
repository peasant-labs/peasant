package storetest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/schema"
)

// SaveSessionCopy saves entries as the active generation of a session, as a
// harvest does. Called again with more entries, it is the session after it has
// grown. An entry needs its role, its type and its text; the rest is filled in.
func SaveSessionCopy(t *testing.T, db *store.Store, meta schema.UnifiedMetadata, generationID string, entries []schema.SessionEntry) {
	t.Helper()
	generation := indexformat.Generation{
		ID: generationID, Completeness: indexformat.GenerationCompletenessComplete, Metadata: meta,
		SourceEvidenceDigest: strings.Repeat("a", 64),
	}
	blobs := map[schema.SourceEntryRef][]byte{}
	submissions := int64(0)
	for i, entry := range entries {
		entry.SessionID, entry.EntryIndex, entry.Harness = meta.SessionID, i, meta.ModelHarness
		entry.SourceEntryRef = schema.SourceEntryRef(fmt.Sprintf("made-up:%d", i))
		text := ""
		for _, field := range store.AllEntryFields {
			if text == "" {
				text = field.Of(entry)
			}
		}
		if entry.Role == schema.RoleUser && entry.EntryType == schema.EntryTypeText {
			submissions++
		}
		sum := sha256.Sum256([]byte(text))
		generation.Main.Entries = append(generation.Main.Entries, entry)
		generation.Content = append(generation.Content, indexformat.ContentRecord{
			Ref: entry.SourceEntryRef, RelativeBlob: "content/" + string(entry.SourceEntryRef), ByteLength: int64(len(text)), Digest: hex.EncodeToString(sum[:]),
		})
		blobs[entry.SourceEntryRef] = []byte(text)
	}
	turns := ingest.EntriesToTurns(generation.Main.Entries)
	conversation := int64(ingest.ConversationTurnCount(turns))
	generation.TitleRefs = []schema.SourceEntryRef{generation.Main.Entries[0].SourceEntryRef}
	generation.Metadata.Stats = schema.SessionStats{TurnCount: len(turns), ConversationTurnCount: &conversation, InputSubmissionCount: &submissions}
	generation.Metadata.SchemaVersion = ingest.CurrentSchemaVersion
	SeedGenerationPublication(t, db, &meta, indexformat.V2{Generation: generation}, blobs)
}

// OpenForCopies is Open for a store that SaveSessionCopy writes to.
func OpenForCopies(t *testing.T) *store.Store {
	t.Helper()
	root := t.TempDir()
	locker, err := store.NewFileSessionLocker(root)
	if err != nil {
		t.Fatal(err)
	}
	artifacts, err := store.NewOSGenerationArtifactStore(root)
	if err != nil {
		t.Fatal(err)
	}
	return OpenWith(t, store.WithIndexFormats(store.V2IndexFormat()), store.WithGenerationArtifacts(artifacts, locker))
}
