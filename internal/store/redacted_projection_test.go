package store_test

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/redacted_projection.yaml
var redactedProjectionYAML []byte

//go:embed testdata/redacted_projection.manifest.yaml
var redactedProjectionManifestYAML []byte

const (
	projectionFirst  = "projection-first"
	projectionSecond = "projection-second"
)

// otherDigest is a well-formed digest nothing in the fixture has.
var otherDigest = strings.Repeat("e", 64)

type projectionChange struct {
	Name      string `yaml:"name"`
	Field     string `yaml:"field"`
	Value     string `yaml:"value"`
	WantError string `yaml:"wantError"`
}

type projectionSize struct {
	Name     string  `yaml:"name"`
	Repeat   int     `yaml:"repeat"`
	Padding  int     `yaml:"padding"`
	MaxRatio float64 `yaml:"maxRatio"`
}

type projectionCase struct {
	Name            string             `yaml:"name"`
	Asserts         string             `yaml:"asserts"`
	Changes         []projectionChange `yaml:"changes"`
	Edits           []projectionChange `yaml:"edits"`
	Sizes           []projectionSize   `yaml:"sizes"`
	WantDigest      string             `yaml:"wantDigest"`
	Repeat          int                `yaml:"repeat"`
	Sentinels       []string           `yaml:"sentinels"`
	AbsentPart      string             `yaml:"absentPart"`
	PredecessorSlot int                `yaml:"predecessorSlot"`
	SweepRows       []int              `yaml:"sweepRows"`
}

type projectionFixture struct {
	Policy struct {
		Level          redact.RedactionLevel  `yaml:"level"`
		RuleSetVersion string                 `yaml:"ruleSetVersion"`
		CustomPatterns []config.CustomPattern `yaml:"customPatterns"`
		XDG            struct {
			DataHome   string `yaml:"dataHome"`
			ConfigHome string `yaml:"configHome"`
			StateHome  string `yaml:"stateHome"`
		} `yaml:"xdg"`
		EngineIdentity string `yaml:"engineIdentity"`
	} `yaml:"policy"`
	Cases []projectionCase `yaml:"cases"`
	Turn  []struct {
		Role schema.Role      `yaml:"role"`
		Type schema.EntryType `yaml:"type"`
		Text string           `yaml:"text"`
	} `yaml:"turn"`
}

func loadProjectionFixture(t *testing.T) projectionFixture {
	t.Helper()
	var fixture projectionFixture
	decodeStrictYAML(t, redactedProjectionYAML, &fixture, "redacted projection cases")
	var manifest struct {
		RequiredNames []string `yaml:"requiredNames"`
	}
	decodeStrictYAML(t, redactedProjectionManifestYAML, &manifest, "redacted projection manifest")
	var names []string
	for _, c := range fixture.Cases {
		if c.Name == "" || c.Asserts == "" {
			t.Fatalf("redacted projection case %q has no name or does not say what it asserts", c.Name)
		}
		names = append(names, c.Name)
	}
	if got, want := slices.Sorted(slices.Values(names)), slices.Sorted(slices.Values(manifest.RequiredNames)); !slices.Equal(got, want) {
		t.Fatalf("redacted projection cases %v differ from the required names %v", got, want)
	}
	return fixture
}

// policy returns a fresh copy of the fixture policy.
func (f projectionFixture) policy(t *testing.T) store.RedactionPolicy {
	t.Helper()
	patterns, err := config.CustomPatternsToUserPatterns(f.Policy.CustomPatterns)
	if err != nil {
		t.Fatal(err)
	}
	return store.RedactionPolicy{
		Level:          f.Policy.Level,
		RuleSetVersion: f.Policy.RuleSetVersion,
		CustomPatterns: patterns,
		XDG:            redact.XDGPaths{DataHome: f.Policy.XDG.DataHome, ConfigHome: f.Policy.XDG.ConfigHome, StateHome: f.Policy.XDG.StateHome},
		EngineIdentity: f.Policy.EngineIdentity,
	}
}

func TestRedactedProjection(t *testing.T) {
	t.Parallel()
	fixture := loadProjectionFixture(t)
	runs := map[string]func(*testing.T, projectionFixture, projectionCase){
		"policy_digest_covers_every_input":          runPolicyDigestCoversEveryInput,
		"policy_digest_covers_the_code":             runPolicyDigestCoversTheCode,
		"policy_digest_stable_across_runs":          runPolicyDigestStable,
		"policy_digest_canonical_encoding":          runPolicyDigestCanonical,
		"policy_digest_empty_is_explicit":           runPolicyDigestEmptyIsExplicit,
		"policy_validate_refuses_unnameable":        runPolicyValidateRefuses,
		"projection_write_and_read":                 runProjectionWriteAndRead,
		"projection_write_refuses":                  runProjectionWriteRefuses,
		"projection_immutable_per_digest":           runProjectionImmutable,
		"projection_idempotent_same_payload":        runProjectionIdempotent,
		"projection_shares_unchanged_findings":      runProjectionSharesFindings,
		"projection_corrupt_refused":                runProjectionCorruptRefused,
		"projection_replaces_old_policies":          runProjectionReplacesOldPolicies,
		"projection_choices_change_only_the_output": runProjectionChoices,
		"projection_ignores_live_values":            runProjectionIgnoresLiveValues,
		"projection_late_write_does_not_stay":       runProjectionLateWrite,
		"projection_cascade_on_generation_delete":   runProjectionCascade,
		"projection_storage_overhead":               runProjectionStorageOverhead,
		"projection_holds_no_raw_text":              runProjectionHoldsNoRawText,
		"projection_migration_forward_only":         runProjectionMigration,
		"projection_level_check_is_closed":          runProjectionClosedChecks,
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			run, ok := runs[c.Name]
			if !ok {
				t.Fatalf("no driver runs case %q", c.Name)
			}
			run(t, fixture, c)
		})
	}
}

// policyLeafFields lists every field of a policy that holds a value, by path.
func policyLeafFields(typ reflect.Type, prefix string) []string {
	switch typ.Kind() {
	case reflect.Struct:
		var leaves []string
		for i := range typ.NumField() {
			leaves = append(leaves, policyLeafFields(typ.Field(i).Type, prefix+"."+typ.Field(i).Name)...)
		}
		return leaves
	case reflect.Slice:
		return policyLeafFields(typ.Elem(), prefix)
	default:
		return []string{strings.TrimPrefix(prefix, ".")}
	}
}

// changeField sets one string field of a struct by path. A slice in the path
// means its first element.
func changeField(t *testing.T, target any, change projectionChange) {
	t.Helper()
	value := reflect.ValueOf(target).Elem()
	for name := range strings.SplitSeq(change.Field, ".") {
		if value.Kind() == reflect.Slice {
			value = value.Index(0)
		}
		value = value.FieldByName(name)
	}
	if value.Kind() != reflect.String {
		t.Fatalf("field %q is not a string field", change.Field)
	}
	if value.String() == change.Value {
		t.Fatalf("change %q sets %s to the value it already has", change.Name, change.Field)
	}
	value.SetString(change.Value)
}

func policyDigest(t *testing.T, policy store.RedactionPolicy) string {
	t.Helper()
	digest, err := policy.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func runPolicyDigestCoversEveryInput(t *testing.T, f projectionFixture, c projectionCase) {
	seen := map[string]string{policyDigest(t, f.policy(t)): "the unchanged policy"}
	var fields []string
	for _, change := range c.Changes {
		fields = append(fields, change.Field)
		policy := f.policy(t)
		changeField(t, &policy, change)
		digest := policyDigest(t, policy)
		if other, repeated := seen[digest]; repeated {
			t.Errorf("change %q gives the digest of %s; a stale projection would be served after that input changed", change.Name, other)
		}
		seen[digest] = change.Name
	}
	want := policyLeafFields(reflect.TypeFor[store.RedactionPolicy](), "")
	if got := slices.Sorted(slices.Values(fields)); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Errorf("the fixture changes fields %v, and RedactionPolicy has %v; add the field to Digest and a change to the fixture", got, want)
	}
}

func runPolicyDigestStable(t *testing.T, f projectionFixture, c projectionCase) {
	first, second := policyDigest(t, f.policy(t)), policyDigest(t, f.policy(t))
	if first != c.WantDigest || second != c.WantDigest {
		t.Fatalf("digests = %s and %s, want %s", first, second, c.WantDigest)
	}
}

func runPolicyDigestCoversTheCode(t *testing.T, f projectionFixture, _ projectionCase) {
	policy := f.policy(t)
	var digests []string
	for _, code := range []struct {
		module, goRE2 string
		steps, format int
	}{
		{store.RedactModuleVersion, store.GoRE2ModuleVersion, store.RedactionStepsVersion, findings.FormatVersion},
		{store.RedactModuleVersion + "-other", store.GoRE2ModuleVersion, store.RedactionStepsVersion, findings.FormatVersion},
		{store.RedactModuleVersion, store.GoRE2ModuleVersion + "-other", store.RedactionStepsVersion, findings.FormatVersion},
		{store.RedactModuleVersion, store.GoRE2ModuleVersion, store.RedactionStepsVersion + 1, findings.FormatVersion},
		{store.RedactModuleVersion, store.GoRE2ModuleVersion, store.RedactionStepsVersion, findings.FormatVersion + 1},
	} {
		digest, err := policy.DigestWithCodeForTest(code.module, code.goRE2, code.steps, code.format)
		if err != nil {
			t.Fatal(err)
		}
		digests = append(digests, digest)
	}
	if digests[0] != policyDigest(t, policy) {
		t.Error("Digest does not use the versions of this build")
	}
	if slices.Sort(digests); len(slices.Compact(digests)) != 5 {
		t.Errorf("a version of the code does not change the digest: %v", digests)
	}
	module, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	for name, version := range map[string]string{"github.com/peasant-labs/redact": store.RedactModuleVersion, "github.com/wasilibs/go-re2": store.GoRE2ModuleVersion} {
		if want := name + " " + version + "\n"; !bytes.Contains(module, []byte(want)) {
			t.Errorf("go.mod does not require %q; set its version in store/redaction_policy.go to the one go.mod requires, so findings of the old version are not used", want)
		}
	}
}

func runPolicyDigestCanonical(t *testing.T, f projectionFixture, c projectionCase) {
	want := policyDigest(t, f.policy(t))
	reordered := f.policy(t)
	slices.Reverse(reordered.CustomPatterns)
	if policyDigest(t, reordered) == want {
		t.Error("the order of the custom patterns does not change the digest, and it can change the redacted text")
	}
	moved := f.policy(t)
	joined := moved.XDG.DataHome + moved.XDG.ConfigHome
	for _, change := range c.Changes {
		changeField(t, &moved, change)
	}
	if moved.XDG.DataHome+moved.XDG.ConfigHome != joined {
		t.Fatalf("the fixture moves no characters: %q and %q", moved.XDG.DataHome+moved.XDG.ConfigHome, joined)
	}
	if got := policyDigest(t, moved); got == want {
		t.Error("moving characters between two values kept the digest; the values need a length prefix")
	}
}

func runPolicyDigestEmptyIsExplicit(t *testing.T, f projectionFixture, _ projectionCase) {
	none := f.policy(t)
	none.CustomPatterns, none.XDG = nil, redact.XDGPaths{}
	empty := none
	empty.CustomPatterns = []redact.UserPattern{}
	one := none
	one.CustomPatterns = []redact.UserPattern{{}}
	if policyDigest(t, none) != policyDigest(t, empty) {
		t.Error("a nil and an empty pattern list give two digests")
	}
	if policyDigest(t, none) == policyDigest(t, one) {
		t.Error("no pattern and one empty pattern give one digest")
	}
}

func runPolicyValidateRefuses(t *testing.T, f projectionFixture, c projectionCase) {
	if err := f.policy(t).Validate(); err != nil {
		t.Fatalf("the fixture policy is refused: %v", err)
	}
	for _, change := range c.Changes {
		policy := f.policy(t)
		changeField(t, &policy, change)
		if err := policy.Validate(); err == nil || !strings.Contains(err.Error(), change.WantError) {
			t.Errorf("%s: Validate = %v, want an error with %q", change.Name, err, change.WantError)
		}
		if digest, err := policy.Digest(); err == nil || digest != "" {
			t.Errorf("%s: Digest = %q, %v; want no digest and an error", change.Name, digest, err)
		}
	}
}

// projectionStore is a real store with one captured session.
type projectionStore struct {
	*store.Store
	id       schema.SessionID
	entry    ingest.StoreEntry
	revision int64
	identity string
	// shiftedBy puts this many new messages before the turns.
	shiftedBy int
	// nested puts a tool call and its result under the reply they belong to, as
	// a harness does. A publication needs that.
	nested bool
}

func openProjectionStore(t *testing.T) *projectionStore {
	t.Helper()
	s := openSnapshotStore(t)
	entry := publicationEntry(t, "f7f7f7f7-f7f7-47f7-87f7-f7f7f7f7f7f7")
	return &projectionStore{Store: s, id: entry.Metadata.SessionID, entry: entry, revision: capturePublication(t, s, entry), identity: strings.Repeat("c", 64)}
}

// activate saves a generation of repeat copies of the fixture turn. The store
// keeps the text of an entry in its body row, and in a content blob only the
// content no entry shows. So each generation also has one such blob, which
// fills more than one chunk. padding makes each entry longer by that many
// bytes.
func (s *projectionStore) activate(t *testing.T, f projectionFixture, generationID string, repeat, padding int, sentinels ...string) {
	t.Helper()
	activation := snapshotActivation(s.id, generationID, "unused")
	generation := &activation.Generation.Generation
	generation.Metadata = *s.entry.Metadata
	generation.Main.Entries, generation.Content = nil, nil
	activation.Blobs = map[schema.SourceEntryRef][]byte{}
	blob := func(ref schema.SourceEntryRef, text string) {
		sum := sha256.Sum256([]byte(text))
		generation.Content = append(generation.Content, indexformat.ContentRecord{Ref: ref, RelativeBlob: "content/" + string(ref), ByteLength: int64(len(text)), Digest: hex.EncodeToString(sum[:])})
		activation.Blobs[ref] = []byte(text)
	}
	for n := range s.shiftedBy {
		text, ref := fmt.Sprintf("New first message %d", n), schema.SourceEntryRef(fmt.Sprintf("projection:new-%d", n))
		generation.Main.Entries = append(generation.Main.Entries, schema.SessionEntry{SessionID: s.id, EntryIndex: n, Harness: s.entry.Metadata.ModelHarness, EntryType: schema.EntryTypeText, Role: schema.RoleUser, ContentPreview: &text, SourceEntryRef: ref})
		blob(ref, text)
	}
	for n := range repeat {
		for _, part := range f.Turn {
			index := len(generation.Main.Entries)
			text := strings.NewReplacer("SENTINELS", strings.Join(sentinels, " "), "N", strconv.Itoa(n)).Replace(part.Text) + strings.Repeat("example padding ", padding/16)
			ref := schema.SourceEntryRef(fmt.Sprintf("projection:%d", index))
			entry := schema.SessionEntry{SessionID: s.id, EntryIndex: index, Harness: s.entry.Metadata.ModelHarness, EntryType: part.Type, Role: part.Role, ContentPreview: &text, SourceEntryRef: ref}
			callID := fmt.Sprintf("call-%d", n)
			switch part.Type {
			case schema.EntryTypeToolUse:
				tool := "Bash"
				entry.HasToolUse, entry.ToolNamesCSV, entry.ToolInput, entry.ToolCallID = true, &tool, &text, &callID
			case schema.EntryTypeToolResult:
				entry.ToolOutput, entry.ToolCallID = &text, &callID
			}
			if s.nested && part.Type != schema.EntryTypeText {
				reply := index - 1
				for generation.Main.Entries[reply].Depth > 0 {
					reply--
				}
				entry.Depth, entry.ParentIndex = 1, &reply
			}
			generation.Main.Entries = append(generation.Main.Entries, entry)
			blob(ref, text)
		}
	}
	hidden := []byte("content no entry shows " + strings.Join(sentinels, " ") + strings.Repeat(" example padding", 100<<10/16))
	hiddenSum := sha256.Sum256(hidden)
	generation.Content = append(generation.Content, indexformat.ContentRecord{Ref: "projection:hidden", RelativeBlob: "content/hidden", ByteLength: int64(len(hidden)), Digest: hex.EncodeToString(hiddenSum[:])})
	activation.Blobs["projection:hidden"] = hidden
	generation.Segments = []indexformat.ContextSegment{{
		PhysicalSourceID: "projection-source", Coordinates: indexformat.SegmentCoordinates{Kind: indexformat.CoordinateKindSnapshotOnly},
		Inclusion: indexformat.SegmentInclusionInherited, CapturedRefs: []schema.SourceEntryRef{"projection:hidden"},
	}}
	slices.SortFunc(generation.Content, func(a, b indexformat.ContentRecord) int { return strings.Compare(string(a.Ref), string(b.Ref)) })
	generation.TitleRefs = []schema.SourceEntryRef{generation.Main.Entries[0].SourceEntryRef}
	count := int64(repeat)
	generation.Metadata.Stats = schema.SessionStats{TurnCount: repeat, InputSubmissionCount: &count}
	activation.CaptureRevision = s.revision
	activation.ContentCapture = ingest.SessionContentCaptureWrite{Status: ingest.ContentCaptureComplete, SourceAuthority: ingest.ContentSourceNewIngest, TranscriptOrigin: ingest.TranscriptOriginFile, CaptureFormat: ingest.ContentCaptureFormatFull, CapturedAtMs: 1}
	state, err := s.ReadIndexState(t.Context(), s.id)
	if err != nil {
		t.Fatal(err)
	}
	activation.ExpectedState, activation.ArtifactIdentity, activation.IndexedInputHash = state, &s.identity, &s.identity
	if _, err := s.ActivateGeneration(t.Context(), activation); err != nil {
		t.Fatalf("save generation %s: %v", generationID, err)
	}
}

// entries reads the saved entries back, in full.
func (s *projectionStore) entries(t *testing.T) (generationID string, entries []schema.SessionEntry) {
	t.Helper()
	if err := s.WithSessionSnapshot(t.Context(), s.id, func(read indexformat.ReadSnapshot) error {
		if !read.FullContentVerified {
			t.Fatal("the snapshot does not hold the full saved content")
		}
		generationID, entries = read.GenerationID, read.Main.Entries
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return generationID, entries
}

// redaction is the result of redacting the current generation.
type redaction struct {
	projection store.RedactedProjection
	records    []findings.Record
	entries    []schema.SessionEntry
	scanned    int
}

// redact redacts the current generation as a publication would, with what the
// store already holds under the policy, and writes nothing.
func (s *projectionStore) redact(t *testing.T, policy store.RedactionPolicy) redaction {
	t.Helper()
	// The engine of this build decides these two, not the fixture.
	policy = store.CurrentRedactionPolicy(policy.Level, policy.CustomPatterns, policy.XDG)
	recorder, err := push.NewFindingsRecorder(policy)
	if err != nil {
		t.Fatal(err)
	}
	generationID, raw := s.entries(t)
	digest := policyDigest(t, policy)
	result, err := recorder.RedactEntries(raw, s.findings(t, digest))
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range result.Records {
		if record.Uncovered {
			t.Fatalf("the findings do not cover entry %d", record.EntryIndex)
		}
	}
	return redaction{
		projection: store.RedactedProjection{
			SessionID: s.id, GenerationID: generationID, RedactionPolicyDigest: digest, ChoicesDigest: store.NoRedactionChoices,
			RedactionLevel: policy.Level, RuleSetVersion: policy.RuleSetVersion, EngineIdentity: policy.EngineIdentity,
			OutputDigest: result.Output.String(), CreatedAtMs: 1700000000000,
		},
		records: result.Records, entries: result.Entries, scanned: result.Scanned,
	}
}

func (s *projectionStore) findings(t *testing.T, policyDigest string) map[findings.Digest]findings.Record {
	t.Helper()
	stored, err := s.RedactionFindings(t.Context(), s.id, policyDigest)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func (s *projectionStore) write(t *testing.T, r redaction) {
	t.Helper()
	if err := s.StoreRedactedProjection(t.Context(), r.projection, r.records); err != nil {
		t.Fatal(err)
	}
}

func (s *projectionStore) read(t *testing.T, want store.RedactedProjection) (store.RedactedProjection, bool) {
	t.Helper()
	got, ok, err := s.RedactedProjection(t.Context(), want.SessionID, want.GenerationID, want.RedactionPolicyDigest, want.ChoicesDigest)
	if err != nil {
		t.Fatal(err)
	}
	return got, ok
}

// requireStored fails unless the projection reads back unchanged and the
// entries rebuilt from the stored findings are the redacted ones.
func (s *projectionStore) requireStored(t *testing.T, want redaction) {
	t.Helper()
	got, ok := s.read(t, want.projection)
	if !ok || got != want.projection {
		t.Fatalf("the projection reads back as %+v, found %t; want %+v", got, ok, want.projection)
	}
	_, raw := s.entries(t)
	rebuilt, err := push.RebuildEntries(got, raw, s.findings(t, want.projection.RedactionPolicyDigest))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rebuilt.Entries, want.entries) {
		t.Fatal("the entries rebuilt from the store are not the redacted ones")
	}
}

func (s *projectionStore) requireAbsent(t *testing.T, p store.RedactedProjection) {
	t.Helper()
	if got, ok := s.read(t, p); ok || got != (store.RedactedProjection{}) {
		t.Fatalf("read a projection that is not stored: found %t, %+v", ok, got)
	}
}

// rows returns every stored row of the two tables as text, in a fixed order.
func (s *projectionStore) rows(t *testing.T) (projections, findingsRows []string) {
	t.Helper()
	conn := takeConn(t, s.PoolForTest())
	defer s.PoolForTest().Put(conn)
	read := func(query string) []string {
		var rows []string
		if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{ResultFunc: func(stmt *sqlite.Stmt) error {
			var row strings.Builder
			for i := range stmt.ColumnCount() {
				value := make([]byte, stmt.ColumnLen(i))
				stmt.ColumnBytes(i, value)
				fmt.Fprintf(&row, "%q ", value)
			}
			rows = append(rows, row.String())
			return nil
		}}); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	return read(`SELECT * FROM session_redacted_projections`), read(`SELECT * FROM session_redaction_findings ORDER BY body_id`)
}

func (s *projectionStore) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	conn := takeConn(t, s.PoolForTest())
	defer s.PoolForTest().Put(conn)
	return queryInt(t, conn, query, args...)
}

func (s *projectionStore) requireNoForeignKeyDamage(t *testing.T) {
	t.Helper()
	if broken := s.count(t, `SELECT COUNT(*) FROM pragma_foreign_key_check`); broken != 0 {
		t.Fatalf("%d rows reference something that is gone", broken)
	}
}

// seeded returns a store with one saved generation and its redaction, written.
func seededProjection(t *testing.T, f projectionFixture, repeat int) (*projectionStore, redaction) {
	t.Helper()
	s := openProjectionStore(t)
	s.activate(t, f, projectionFirst, repeat, 0, "example.person@example.test")
	r := s.redact(t, f.policy(t))
	s.write(t, r)
	return s, r
}

func runProjectionWriteAndRead(t *testing.T, f projectionFixture, c projectionCase) {
	s := openProjectionStore(t)
	s.activate(t, f, projectionFirst, c.Repeat, 100<<10, "example.person@example.test")
	if chunks := s.count(t, `SELECT COALESCE(MAX(chunk_index), -1) + 1 FROM session_content_chunks`); chunks < 2 {
		t.Fatalf("the content blob has %d chunks; this case needs more than one", chunks)
	}
	r := s.redact(t, f.policy(t))
	s.requireAbsent(t, r.projection)
	s.write(t, r)
	s.requireStored(t, r)

	policy := store.CurrentRedactionPolicy(redact.Standard, f.policy(t).CustomPatterns, f.policy(t).XDG)
	redactor, err := redact.NewRedactor(policy.Level, policy.CustomPatterns, policy.XDG)
	if err != nil {
		t.Fatal(err)
	}
	_, raw := s.entries(t)
	want, err := push.RedactEntries(redactor, slices.Clone(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.entries, want) || reflect.DeepEqual(raw, want) {
		t.Fatal("the stored result is not what RedactEntries gives, or nothing was redacted")
	}
	otherGeneration, otherPolicy, otherChoices := r.projection, r.projection, r.projection
	otherGeneration.GenerationID, otherPolicy.RedactionPolicyDigest, otherChoices.ChoicesDigest = projectionSecond, otherDigest, otherDigest
	for _, other := range []store.RedactedProjection{otherGeneration, otherPolicy, otherChoices} {
		s.requireAbsent(t, other)
	}
	if found := s.findings(t, otherDigest); len(found) != 0 {
		t.Fatalf("another policy finds %d of these findings", len(found))
	}
}

func runProjectionWriteRefuses(t *testing.T, f projectionFixture, c projectionCase) {
	s := openProjectionStore(t)
	s.activate(t, f, projectionFirst, 1, 0, "example.person@example.test")
	refuse := func(t *testing.T, r redaction, want string) {
		t.Helper()
		if err := s.StoreRedactedProjection(t.Context(), r.projection, r.records); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("write = %v, want an error with %q", err, want)
		}
		if projections, rows := s.rows(t); len(projections)+len(rows) != 0 {
			t.Fatalf("the refused write left %v and %v", projections, rows)
		}
	}
	for _, edit := range c.Edits {
		t.Run(edit.Name, func(t *testing.T) {
			r := s.redact(t, f.policy(t))
			changeField(t, &r.projection, edit)
			refuse(t, r, edit.WantError)
		})
	}
	t.Run("record-that-cannot-be-applied", func(t *testing.T) {
		r := s.redact(t, f.policy(t))
		r.records[0].Fields = []findings.Field{{Name: "toolOutput", Findings: []findings.Finding{{Rule: "email", Category: redact.CategoryPII}}}}
		refuse(t, r, "redaction findings are not valid")
	})
	t.Run("record-of-an-entry-that-is-not-saved", func(t *testing.T) {
		r := s.redact(t, f.policy(t))
		r.records[0].EntryIndex = len(r.records)
		refuse(t, r, "has no saved entry")
	})
}

func runProjectionImmutable(t *testing.T, f projectionFixture, _ projectionCase) {
	s, r := seededProjection(t, f, 1)
	other := r
	other.projection.OutputDigest = otherDigest
	if err := s.StoreRedactedProjection(t.Context(), other.projection, other.records); !errors.Is(err, store.ErrProjectionImmutable) {
		t.Fatalf("second write = %v, want ErrProjectionImmutable", err)
	}
	s.requireStored(t, r)
}

func runProjectionIdempotent(t *testing.T, f projectionFixture, _ projectionCase) {
	s, r := seededProjection(t, f, 1)
	projections, rows := s.rows(t)
	again := s.redact(t, f.policy(t))
	if again.scanned != 0 {
		t.Fatalf("the rules read %d entries that have stored findings", again.scanned)
	}
	again.projection.CreatedAtMs++
	s.write(t, again)
	if afterProjections, afterRows := s.rows(t); !slices.Equal(afterProjections, projections) || !slices.Equal(afterRows, rows) {
		t.Fatal("writing the same result again changed what is stored")
	}
	s.requireStored(t, r)
}

func runProjectionSharesFindings(t *testing.T, f projectionFixture, c projectionCase) {
	for _, rows := range c.SweepRows {
		t.Run(fmt.Sprintf("sweep-of-%d-rows", rows), func(t *testing.T) {
			s, first := seededProjection(t, f, c.Repeat)
			_, before := s.rows(t)
			s.activate(t, f, projectionSecond, c.Repeat+1, 0, "example.person@example.test")
			s.SetSweepRowsForTest(t, rows)
			if _, err := s.SweepSession(t.Context(), s.id); err != nil {
				t.Fatal(err)
			}
			if left := s.count(t, `SELECT COUNT(*) FROM session_generations WHERE generation_id = ?`, projectionFirst); left != 0 {
				t.Fatal("the sweep kept the superseded generation; this case needs it gone")
			}
			second := s.redact(t, f.policy(t))
			if second.scanned != len(f.Turn) {
				t.Fatalf("the rules read %d entries, want the %d new ones", second.scanned, len(f.Turn))
			}
			s.write(t, second)
			s.requireStored(t, second)
			s.requireAbsent(t, first.projection)
			projections, after := s.rows(t)
			if len(projections) != 1 || len(after) != len(before)+len(f.Turn) {
				t.Fatalf("the session has %d projections and %d findings rows, want 1 and %d", len(projections), len(after), len(before)+len(f.Turn))
			}
			for _, row := range before {
				if !slices.Contains(after, row) {
					t.Fatalf("the row of an unchanged entry is gone or changed: %s", row)
				}
			}
		})
	}
}

func runProjectionCorruptRefused(t *testing.T, f projectionFixture, c projectionCase) {
	const (
		failsAtRead    = "read"
		failsAtRebuild = "rebuild"
		failsAsMissing = "missing"
	)
	for _, change := range c.Changes {
		t.Run(change.Name, func(t *testing.T) {
			t.Parallel()
			s, r := seededProjection(t, f, 1)
			_, intact := s.rows(t)
			publicationSQL(t, s.Store, strings.ReplaceAll(change.Value, "OTHER", otherDigest))
			projection, ok := s.read(t, r.projection)
			if !ok {
				t.Fatal("the damage removed the projection row")
			}
			_, raw := s.entries(t)
			stored, err := s.RedactionFindings(t.Context(), s.id, projection.RedactionPolicyDigest)
			if change.WantError == failsAtRead {
				if !errors.Is(err, store.ErrProjectionCorrupt) || stored != nil {
					t.Fatalf("read = %v, %v; want nothing and ErrProjectionCorrupt", stored, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			rebuilt, err := push.RebuildEntries(projection, raw, stored)
			want := push.ErrFindingsMismatch
			if change.WantError != failsAtRebuild {
				want = push.ErrFindingsMissing
			}
			if !errors.Is(err, want) || rebuilt.Entries != nil {
				t.Fatalf("rebuild = %v, %v; want nothing and %v", rebuilt.Entries, err, want)
			}
			// The right result, written over the damage.
			err = s.StoreRedactedProjection(t.Context(), r.projection, r.records)
			if change.WantError == failsAsMissing {
				if _, after := s.rows(t); err != nil || !slices.Equal(after, intact) {
					t.Fatalf("writing the missing rows again = %v, and the rows are %v", err, after)
				}
			} else if !errors.Is(err, store.ErrProjectionCorrupt) && !errors.Is(err, store.ErrProjectionImmutable) {
				t.Fatalf("writing over damaged rows = %v, want a refusal", err)
			}
			if err := s.InvalidateRedactedProjection(t.Context(), s.id); err != nil {
				t.Fatal(err)
			}
			if projections, rows := s.rows(t); len(projections)+len(rows) != 0 {
				t.Fatalf("invalidation left %v and %v", projections, rows)
			}
			s.write(t, r)
			s.requireStored(t, r)
		})
	}
}

func runProjectionReplacesOldPolicies(t *testing.T, f projectionFixture, c projectionCase) {
	s, r := seededProjection(t, f, 2)
	_, first := s.rows(t)
	for i := range c.Repeat {
		policy := f.policy(t)
		policy.CustomPatterns[0].Replacement = fmt.Sprintf("<HOST_%d>", i)
		next := s.redact(t, policy)
		if next.scanned != len(next.entries) {
			t.Fatalf("policy %d reused findings of another policy: the rules read %d of %d entries", i, next.scanned, len(next.entries))
		}
		s.write(t, next)
		s.requireStored(t, next)
		s.requireAbsent(t, r.projection)
		if projections, rows := s.rows(t); len(projections) != 1 || len(rows) != len(first) {
			t.Fatalf("after %d policies the session has %d projections and %d findings rows, want 1 and %d", i+2, len(projections), len(rows), len(first))
		}
		r = next
	}
}

func runProjectionChoices(t *testing.T, f projectionFixture, _ projectionCase) {
	s, r := seededProjection(t, f, 1)
	_, before := s.rows(t)
	chosen := r
	chosen.projection.ChoicesDigest, chosen.projection.OutputDigest = strings.Repeat("2", 64), otherDigest
	s.write(t, chosen)
	s.requireAbsent(t, r.projection)
	if got, ok := s.read(t, chosen.projection); !ok || got != chosen.projection {
		t.Fatalf("the projection with choices reads back as %+v, found %t", got, ok)
	}
	if projections, after := s.rows(t); len(projections) != 1 || !slices.Equal(after, before) {
		t.Fatalf("a choice left %d projections or changed the findings", len(projections))
	}
	if again := s.redact(t, f.policy(t)); again.scanned != 0 {
		t.Fatalf("after a choice the rules read %d entries again", again.scanned)
	}
}

func runProjectionIgnoresLiveValues(t *testing.T, f projectionFixture, _ projectionCase) {
	s, r := seededProjection(t, f, 1)
	overflow := `{"exampleUnknownStat":1}`
	for _, update := range []store.CapturedStats{
		{SessionID: s.id, Source: store.StatsSourceHarness, UpdatedAtMs: 1700000000001},
		{SessionID: s.id, Source: store.StatsSourceHarness, UpdatedAtMs: 1700000000002, Overflow: &overflow},
	} {
		if _, err := s.UpsertCapturedStats(t.Context(), update); err != nil {
			t.Fatal(err)
		}
		s.requireStored(t, r)
		again := s.redact(t, f.policy(t))
		if again.scanned != 0 || again.projection.OutputDigest != r.projection.OutputDigest {
			t.Fatalf("a refresh of the statistics changed the result: %d entries read", again.scanned)
		}
		s.write(t, again)
	}
}

// runProjectionLateWrite writes results that no longer belong to the session.
func runProjectionLateWrite(t *testing.T, f projectionFixture, _ projectionCase) {
	t.Run("superseded-generation", func(t *testing.T) {
		s := openProjectionStore(t)
		s.activate(t, f, projectionFirst, 1, 0, "example.person@example.test")
		late := s.redact(t, f.policy(t))
		s.activate(t, f, projectionSecond, 2, 0, "example.person@example.test")
		if err := s.StoreRedactedProjection(t.Context(), late.projection, late.records); !errors.Is(err, store.ErrGenerationNotActive) {
			t.Fatalf("a write for the superseded generation = %v, want ErrGenerationNotActive", err)
		}
		if projections, rows := s.rows(t); len(projections)+len(rows) != 0 {
			t.Fatalf("the refused write left %v and %v", projections, rows)
		}
		right := s.redact(t, f.policy(t))
		s.write(t, right)
		s.requireStored(t, right)
	})
	// A result made from text the session does not hold, under the key of the
	// right one.
	for _, order := range []string{"wrong-text-first", "wrong-text-last"} {
		t.Run(order, func(t *testing.T) {
			s := openProjectionStore(t)
			s.activate(t, f, projectionFirst, 1, 0, "example.person@example.test")
			right := s.redact(t, f.policy(t))
			wrong := right
			wrong.projection.OutputDigest = otherDigest
			wrong.records = slices.Clone(right.records)
			wrong.records[0] = findings.Record{Source: findings.DigestOf("other text"), Output: findings.DigestOf("other output")}
			if order == "wrong-text-last" {
				s.write(t, right)
			}
			s.write(t, wrong)
			_, raw := s.entries(t)
			if got, err := push.RebuildEntries(wrong.projection, raw, s.findings(t, wrong.projection.RedactionPolicyDigest)); !errors.Is(err, push.ErrFindingsMissing) || got.Entries != nil {
				t.Fatalf("a rebuild from the wrong result = %v, %v; want nothing and ErrFindingsMissing", got.Entries, err)
			}
			again := s.redact(t, f.policy(t))
			if again.scanned != 1 {
				t.Fatalf("the rules read %d entries, want the one with the wrong record", again.scanned)
			}
			s.write(t, again)
			s.requireStored(t, right)
		})
	}
}

func runProjectionCascade(t *testing.T, f projectionFixture, c projectionCase) {
	requireLeft := func(t *testing.T, s *projectionStore, projections, findingsRows int) {
		t.Helper()
		if gotProjections, gotRows := s.rows(t); len(gotProjections) != projections || len(gotRows) != findingsRows {
			t.Fatalf("%d projections and %d findings rows are left, want %d and %d", len(gotProjections), len(gotRows), projections, findingsRows)
		}
		s.requireNoForeignKeyDamage(t)
	}
	t.Run("generation-row", func(t *testing.T) {
		s, _ := seededProjection(t, f, 1)
		s.activate(t, f, projectionSecond, 2, 0, "example.person@example.test")
		publicationSQL(t, s.Store, `DELETE FROM session_generations WHERE generation_id = ?`, projectionFirst)
		requireLeft(t, s, 0, len(f.Turn))
	})
	for _, rows := range c.SweepRows {
		t.Run(fmt.Sprintf("superseded-generation-sweep-of-%d-rows", rows), func(t *testing.T) {
			s, _ := seededProjection(t, f, 1)
			s.activate(t, f, projectionSecond, 2, 0, "example.person@example.test")
			s.SetSweepRowsForTest(t, rows)
			if _, err := s.SweepSession(t.Context(), s.id); err != nil {
				t.Fatal(err)
			}
			requireLeft(t, s, 0, len(f.Turn))
			report, err := s.VerifyContent(t.Context(), false)
			if err != nil {
				t.Fatal(err)
			}
			if report.OrphanBlobs != 0 || report.OrphanBodies != 0 {
				t.Fatalf("the verification counts %d orphan blobs and %d orphan bodies", report.OrphanBlobs, report.OrphanBodies)
			}
		})
	}
	// The first entry changes, so its old text goes with the sweep. No result
	// of the new generation is written, and nothing that is left may
	// name the old text.
	for _, rows := range c.SweepRows {
		t.Run(fmt.Sprintf("replaced-text-sweep-of-%d-rows", rows), func(t *testing.T) {
			s, _ := seededProjection(t, f, 1)
			s.activate(t, f, projectionSecond, 1, 0, "other.person@example.test")
			requireLeft(t, s, 1, len(f.Turn))
			s.SetSweepRowsForTest(t, rows)
			if _, err := s.SweepSession(t.Context(), s.id); err != nil {
				t.Fatal(err)
			}
			requireLeft(t, s, 0, 0)
		})
	}
	t.Run("interrupted-sweep", func(t *testing.T) {
		s, _ := seededProjection(t, f, 1)
		s.activate(t, f, projectionSecond, 1, 0, "other.person@example.test")
		s.SetSweepRowsForTest(t, 1)
		// Each pass is stopped one delete later than the one before it.
		for kept := 2*len(f.Turn) - 1; kept >= len(f.Turn); kept-- {
			publicationSQL(t, s.Store, fmt.Sprintf(`CREATE TRIGGER stop_sweep BEFORE DELETE ON session_entry_bodies
WHEN (SELECT COUNT(*) FROM session_entry_bodies) <= %d BEGIN SELECT RAISE(ABORT, 'interrupted'); END`, kept))
			_, err := s.SweepSession(t.Context(), s.id)
			publicationSQL(t, s.Store, `DROP TRIGGER stop_sweep`)
			if stopped := err != nil; stopped != (kept > len(f.Turn)) {
				t.Fatalf("the sweep that may keep %d entries = %v", kept, err)
			}
			old := s.count(t, `SELECT COUNT(*) FROM session_entry_bodies WHERE instr(content_preview, 'example.person') > 0`)
			if old != kept-len(f.Turn) {
				t.Fatalf("%d old texts are left, want %d", old, kept-len(f.Turn))
			}
			// Findings are left only beside the old text.
			requireLeft(t, s, 0, old)
		}
		requireLeft(t, s, 0, 0)
	})
	t.Run("pruned-session", func(t *testing.T) {
		s, _ := seededProjection(t, f, 1)
		if _, err := s.PruneSessions(t.Context(), []ingest.SessionID{s.id}); err != nil {
			t.Fatal(err)
		}
		requireLeft(t, s, 0, 0)
	})
	t.Run("repaired-content", func(t *testing.T) {
		s, _ := seededProjection(t, f, 1)
		publicationSQL(t, s.Store, `DROP TRIGGER session_entry_bodies_immutable`)
		publicationSQL(t, s.Store, `UPDATE session_entry_bodies SET content_preview = 'damaged' WHERE entry_index = 0`)
		// Nothing can be redacted from the damaged text: the read refuses it.
		if err := s.WithSessionSnapshot(t.Context(), s.id, func(indexformat.ReadSnapshot) error { return nil }); err == nil {
			t.Fatal("the damaged entry can be read")
		}
		if _, _, err := push.LoadPublicationInput(t.Context(), s, string(s.id)); err == nil {
			t.Fatal("the damaged entry can be published")
		}
		publicationSQL(t, s.Store, `UPDATE sessions SET artifact_hash = ?, indexed_input_hash = NULL`, s.identity)
		s.activate(t, f, projectionSecond, 1, 0, "example.person@example.test")
		if saved := s.count(t, `SELECT COUNT(*) FROM session_generations WHERE generation_id = ?`, projectionSecond); saved != 0 {
			t.Fatal("the store saved a new generation; this case needs a repair in place")
		}
		// The repair writes the text again, so its findings are gone. The same
		// result can be written again.
		requireLeft(t, s, 1, 0)
		again := s.redact(t, f.policy(t))
		s.write(t, again)
		s.requireStored(t, again)
	})
}

func runProjectionStorageOverhead(t *testing.T, f projectionFixture, c projectionCase) {
	for _, size := range c.Sizes {
		t.Run(size.Name, func(t *testing.T) {
			s := openProjectionStore(t)
			s.activate(t, f, projectionFirst, size.Repeat, size.Padding, "example.person@example.test")
			raw := s.count(t, `SELECT SUM(COALESCE(LENGTH(CAST(content_preview AS BLOB)),0)+COALESCE(LENGTH(CAST(tool_input AS BLOB)),0)+COALESCE(LENGTH(CAST(tool_output AS BLOB)),0)+COALESCE(LENGTH(CAST(extra AS BLOB)),0)+COALESCE(LENGTH(CAST(extra_verbatim AS BLOB)),0)) FROM session_entry_bodies`)
			s.write(t, s.redact(t, f.policy(t)))
			projections := s.count(t, `SELECT SUM(LENGTH(session_id)+LENGTH(generation_id)+LENGTH(redaction_policy_digest)+LENGTH(choices_digest)+LENGTH(redaction_level)+LENGTH(rule_set_version)+LENGTH(engine_identity)+LENGTH(output_digest)+8) FROM session_redacted_projections`)
			rows := s.count(t, `SELECT SUM(8+LENGTH(policy_digest)+LENGTH(source_digest)+LENGTH(output_digest)+COALESCE(LENGTH(findings),0)) FROM session_redaction_findings`)
			ratio := float64(projections+rows) / float64(raw)
			t.Logf("%d entries, each with one address: raw %d bytes, stored %d bytes, ratio %.3f, accepted %.2f", size.Repeat*len(f.Turn), raw, projections+rows, ratio, size.MaxRatio)
			if raw == 0 || rows == 0 || size.MaxRatio == 0 {
				t.Fatal("nothing was measured")
			}
			if ratio > size.MaxRatio {
				t.Fatalf("the findings store %.3f times the raw generation, over the accepted %.2f", ratio, size.MaxRatio)
			}
		})
	}
}

func runProjectionHoldsNoRawText(t *testing.T, f projectionFixture, c projectionCase) {
	s := openProjectionStore(t)
	s.activate(t, f, projectionFirst, c.Repeat, 0, c.Sentinels...)
	r := s.redact(t, f.policy(t))
	s.write(t, r)
	s.requireStored(t, r)
	projections, rows := s.rows(t)
	stored := strings.Join(slices.Concat(projections, rows), "\n")
	for _, sentinel := range append(slices.Clone(c.Sentinels), c.AbsentPart) {
		bodies := s.count(t, `SELECT COUNT(*) FROM session_entry_bodies WHERE instr(content_preview, ?) > 0`, sentinel)
		blobs := s.count(t, `SELECT COUNT(*) FROM session_content_chunks WHERE instr(data, CAST(? AS BLOB)) > 0`, sentinel)
		if bodies != len(f.Turn)*c.Repeat || blobs == 0 {
			t.Fatalf("%d entry bodies and %d content chunks hold %q; its absence elsewhere would prove nothing", bodies, blobs, sentinel)
		}
		if strings.Contains(stored, sentinel) {
			t.Errorf("the stored redaction holds the raw text %q", sentinel)
		}
	}
	redacted, err := json.Marshal(r.entries)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(redacted, []byte(c.AbsentPart)) {
		t.Fatalf("the redacted text does not repeat %q, so this case does not test a replacement that keeps a part", c.AbsentPart)
	}
}

func runProjectionMigration(t *testing.T, _ projectionFixture, c projectionCase) {
	path := filepath.Join(t.TempDir(), "predecessor.db")
	store.BuildBehindStoreForTest(t, path, c.PredecessorSlot, func(conn *sqlite.Conn) {
		if tables := queryInt(t, conn, `SELECT COUNT(*) FROM sqlite_master WHERE name IN ('session_redacted_projections', 'session_redaction_findings')`); tables != 0 {
			t.Fatal("the predecessor already has one of the tables")
		}
		v82SeedSession(t, conn, "existing-generation")
	})
	before := v82GenerationRows(t, path)
	plan, err := store.PlanUpgrade(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(plan.Steps, func(step store.UpgradeStep) bool {
		return step.Version == c.PredecessorSlot+1 && step.Cost == store.UpgradeCostQuick
	}) {
		t.Fatalf("plan = %+v, want a quick step to schema %d", plan, c.PredecessorSlot+1)
	}
	if _, err := store.Upgrade(t.Context(), path, store.UpgradeOptions{}); err != nil {
		t.Fatal(err)
	}
	if after := v82GenerationRows(t, path); !slices.Equal(after, before) {
		t.Fatalf("the upgrade changed the generations:\nbefore %v\nafter  %v", before, after)
	}

	conn, err := sqlite.OpenConn(path, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	digest := strings.Repeat("a", 64)
	v82Exec(t, conn, `INSERT INTO session_redaction_findings SELECT MIN(body_id), zeroblob(32), zeroblob(32), zeroblob(32), NULL FROM session_entry_bodies`)
	v82Exec(t, conn, `INSERT INTO session_redacted_projections VALUES(?, 'existing-generation', ?, 'none', 'standard', '3.2.1', 'go-re2', ?, 1)`, v82Session, digest, digest)
	definitions := projectionDefinitions(t, conn)
	if len(definitions) != 2 {
		t.Fatalf("the migration made %v, want two tables and no index", definitions)
	}
	if err := sqlitex.ExecuteScript(conn, store.RedactedProjectionMigrationForTest, nil); err != nil {
		t.Fatalf("run the migration on a store that already has the tables: %v", err)
	}
	if again := projectionDefinitions(t, conn); !slices.Equal(again, definitions) {
		t.Errorf("the second run changed the definitions:\n got %v\nwant %v", again, definitions)
	}
	if rows := queryInt(t, conn, `SELECT (SELECT COUNT(*) FROM session_redacted_projections) + (SELECT COUNT(*) FROM session_redaction_findings)`); rows != 2 {
		t.Errorf("%d rows are left after the second run, want the two written", rows)
	}
}

// projectionDefinitions returns the stored definitions of the two tables and
// any named index on them.
func projectionDefinitions(t *testing.T, conn *sqlite.Conn) []string {
	t.Helper()
	var definitions []string
	if err := sqlitex.ExecuteTransient(conn, `SELECT sql FROM sqlite_master WHERE tbl_name IN ('session_redacted_projections', 'session_redaction_findings') AND sql IS NOT NULL ORDER BY name`, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			definitions = append(definitions, stmt.ColumnText(0))
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	return definitions
}

func runProjectionClosedChecks(t *testing.T, f projectionFixture, _ projectionCase) {
	s, _ := seededProjection(t, f, 1)
	conn := takeConn(t, s.PoolForTest())
	defer s.PoolForTest().Put(conn)
	definitions := projectionDefinitions(t, conn)
	table := definitions[slices.IndexFunc(definitions, func(sql string) bool { return strings.Contains(sql, "redaction_level") })]
	var levels, engines []string
	for _, level := range redact.AllRedactionLevels() {
		levels = append(levels, string(level))
	}
	for _, engine := range redact.AllEngines() {
		engines = append(engines, string(engine))
	}
	for column, declared := range map[string][]string{"redaction_level": levels, "engine_identity": engines} {
		_, list, found := strings.Cut(table, "CHECK("+column+" IN (")
		list, _, closed := strings.Cut(list, ")")
		if !found || !closed {
			t.Fatalf("%s has no closed CHECK:\n%s", column, table)
		}
		accepted := strings.Split(strings.ReplaceAll(list, "'", ""), ",")
		if !slices.Equal(slices.Sorted(slices.Values(accepted)), slices.Sorted(slices.Values(declared))) {
			t.Errorf("%s accepts %v and the redaction module declares %v; add a migration that rebuilds the table", column, accepted, declared)
		}
		for _, value := range declared {
			v82Exec(t, conn, `UPDATE session_redacted_projections SET `+column+` = ?`, value)
		}
		if err := sqlitex.ExecuteTransient(conn, `UPDATE session_redacted_projections SET `+column+` = 'undeclared'`, nil); err == nil {
			t.Errorf("%s accepts an undeclared value", column)
		}
	}
}
