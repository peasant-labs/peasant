package store_test

import (
	_ "embed"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/incomplete_settle_policy.yaml
var incompleteSettlePolicyYAML []byte

//go:embed testdata/incomplete_settle_policy.manifest.yaml
var incompleteSettlePolicyManifestYAML []byte

type incompleteSettleActivationPath string

const (
	incompleteSettlePathSingle incompleteSettleActivationPath = "single"
	incompleteSettlePathBatch  incompleteSettleActivationPath = "batch"
)

type incompleteSettlePolicyCase struct {
	Name          string                         `yaml:"name"`
	Path          incompleteSettleActivationPath `yaml:"path"`
	Policy        string                         `yaml:"policy"`
	SeedSettled   bool                           `yaml:"seedSettled"`
	ExpectSettled bool                           `yaml:"expectSettled"`
}

func buildIncompleteSettleTestGeneration(sid schema.SessionID, genID, text, toolInput, toolOutput string) (indexformat.V2, map[schema.SourceEntryRef][]byte) {
	refs := [3]schema.SourceEntryRef{
		"e_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa1",
		"e_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa2",
		"e_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa3",
	}
	entries := []schema.SessionEntry{
		{
			SessionID: sid, EntryIndex: 0, Harness: defaults.HarnessCodex, EntryType: ingest.EntryTypeText,
			Role: ingest.RoleUser, ContentPreview: &text, SourceEntryRef: refs[0],
		},
		{
			SessionID: sid, EntryIndex: 1, Harness: defaults.HarnessCodex, EntryType: ingest.EntryTypeToolUse,
			Role: ingest.RoleAssistant, ToolInput: &toolInput, SourceEntryRef: refs[1],
		},
		{
			SessionID: sid, EntryIndex: 2, Harness: defaults.HarnessCodex, EntryType: ingest.EntryTypeToolResult,
			Role: ingest.RoleTool, ToolOutput: &toolOutput, SourceEntryRef: refs[2],
		},
	}
	adapterVer := 4
	generation := indexformat.Generation{
		ID:           genID,
		Completeness: indexformat.GenerationCompletenessIncompleteNew,
		Metadata: schema.UnifiedMetadata{
			SchemaVersion:  ingest.CurrentSchemaVersion,
			AdapterVersion: &adapterVer,
			SessionID:      sid,
			ModelHarness:   defaults.HarnessCodex,
			Stats:          schema.SessionStats{TurnCount: len(entries)},
		},
		Main:                 indexformat.Partition{Entries: entries},
		Content:              []indexformat.ContentRecord{{Ref: refs[0]}, {Ref: refs[1]}, {Ref: refs[2]}},
		Aliases:              []indexformat.NativeAlias{{NativeKey: "native-0", Ref: refs[0]}},
		SourceEvidenceDigest: strings.Repeat("a", 64),
		TitleRefs:            []schema.SourceEntryRef{refs[0]},
	}
	blobs := map[schema.SourceEntryRef][]byte{
		refs[0]: []byte(text),
		refs[1]: []byte(toolInput),
		refs[2]: []byte(toolOutput),
	}
	return indexformat.V2{Generation: generation}, blobs
}

func TestIncompleteSettlePolicyPaths(t *testing.T) {
	var fixture struct {
		Cases []incompleteSettlePolicyCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(incompleteSettlePolicyYAML, &fixture); err != nil {
		t.Fatalf("decode incomplete settle policy fixture: %v", err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(incompleteSettlePolicyManifestYAML, "incomplete settle policy")
	if err != nil {
		t.Fatalf("decode incomplete settle policy manifest: %v", err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "incomplete settle policy"); err != nil {
		t.Fatal(err)
	}

	for idx, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			policy, err := ingest.NewIncompleteSettlePolicy(tc.Policy)
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			root := filepath.Join(t.TempDir(), "artifacts")
			artifacts, err := store.NewOSGenerationArtifactStore(root)
			if err != nil {
				t.Fatal(err)
			}
			locks, err := store.NewFileSessionLocker(root)
			if err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(filepath.Join(t.TempDir(), "settle.db"), store.WithIndexFormats(store.V2IndexFormat()), store.WithGenerationArtifacts(artifacts, locks))
			if err != nil {
				t.Fatalf("open store: %v", err)
			}
			defer db.Close()

			sid := fmt.Sprintf("84848484-8484-4848-8484-84848484%04d", idx+1)
			parsedID, err := schema.NewSessionID(sid)
			if err != nil {
				t.Fatal(err)
			}
			parsedProject, err := schema.NewProjectHash(strings.Repeat("a", 64))
			if err != nil {
				t.Fatal(err)
			}
			artifactHash := strings.Repeat("c", 64)
			ingested := int64(2500)
			if err := db.InsertSessions(ctx, []ingest.StoreEntry{{
				Metadata: &ingest.UnifiedMetadata{
					SessionID:     parsedID,
					ModelHarness:  ingest.HarnessCodex,
					Model:         "synthetic-model",
					HostSlug:      "fixture-host",
					SchemaVersion: ingest.CurrentSchemaVersion,
					Timestamp:     ingest.TimestampInfo{Start: 1000, End: 2000, Ingested: &ingested},
					Project:       ingest.ProjectInfo{Name: "repo", Hash: parsedProject, FilePath: "/tmp/repo"},
					Source:        ingest.SourceInfo{Format: ingest.SourceFormatJSONL, FilePath: "/tmp/rollout.jsonl"},
				},
			}}); err != nil {
				t.Fatalf("insert session: %v", err)
			}
			conn, err := db.Pool().Take(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := sqlitex.ExecuteTransient(conn, `UPDATE sessions SET artifact_hash = ? WHERE session_id = ?`, &sqlitex.ExecOptions{Args: []any{artifactHash, sid}}); err != nil {
				db.Pool().Put(conn)
				t.Fatal(err)
			}
			db.Pool().Put(conn)

			if tc.SeedSettled {
				seedGen, seedBlobs := buildIncompleteSettleTestGeneration(parsedID, "gen-seed-allowed", "prefix-seed", "in-seed", "out-seed")
				if _, err := db.ActivateGeneration(ctx, store.GenerationActivation{
					Generation:       seedGen,
					Blobs:            seedBlobs,
					IndexerVersion:   24,
					IndexedAtMs:      1000,
					IncompleteSettle: ingest.IncompleteSettleAllowed,
				}); err != nil {
					t.Fatalf("seed allowed: %v", err)
				}
			}

			gen, blobs := buildIncompleteSettleTestGeneration(parsedID, "gen-"+tc.Name, "prefix-"+tc.Name, "in-"+tc.Name, "out-"+tc.Name)
			act := store.GenerationActivation{
				Generation:       gen,
				Blobs:            blobs,
				IndexerVersion:   24,
				IndexedAtMs:      2000,
				IncompleteSettle: policy,
			}
			switch tc.Path {
			case incompleteSettlePathSingle:
				if _, err := db.ActivateGeneration(ctx, act); err != nil {
					t.Fatalf("ActivateGeneration(%s): %v", tc.Policy, err)
				}
			case incompleteSettlePathBatch:
				batchRes := db.ActivateGenerationBatch(ctx, []store.GenerationActivation{act})
				if len(batchRes) != 1 || batchRes[0].Err != nil {
					t.Fatalf("ActivateGenerationBatch(%s) = %+v", tc.Policy, batchRes)
				}
			default:
				t.Fatalf("unknown activation path %q", tc.Path)
			}

			state, err := db.ReadIndexState(ctx, ingest.SessionID(sid))
			if err != nil || state == nil {
				t.Fatalf("ReadIndexState: %v", err)
			}
			if tc.ExpectSettled {
				if state.IncompleteArtifactHash == nil || state.IncompleteIndexerVersion == nil {
					t.Fatalf("%s (%s): settle columns were nil (%v, %v), want non-nil", tc.Path, tc.Policy, state.IncompleteArtifactHash, state.IncompleteIndexerVersion)
				}
			} else {
				if state.IncompleteArtifactHash != nil || state.IncompleteIndexerVersion != nil {
					t.Fatalf("%s (%s): settle columns = (%v, %v), want (nil, nil)", tc.Path, tc.Policy, state.IncompleteArtifactHash, state.IncompleteIndexerVersion)
				}
			}
		})
	}
}
