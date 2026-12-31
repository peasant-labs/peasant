package push_test

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"math/rand"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/redaction_findings.yaml
var redactionFindingsYAML []byte

//go:embed testdata/redaction_findings.manifest.yaml
var redactionFindingsManifestYAML []byte

type findingsParityCase struct {
	Name       string         `yaml:"name"`
	Harness    schema.Harness `yaml:"harness"`
	Text       string         `yaml:"text"`
	ToolInput  string         `yaml:"toolInput"`
	ToolOutput string         `yaml:"toolOutput"`
	EntryID    string         `yaml:"entryID"`
	Extra      string         `yaml:"extra"`
	Rules      []string       `yaml:"rules"`
	Absent     []string       `yaml:"absent"`
}

func (c findingsParityCase) entry() schema.SessionEntry {
	entry := schema.SessionEntry{SessionID: "findings-session", Harness: c.Harness, EntryType: schema.EntryTypeText, Role: schema.RoleUser}
	if entry.Harness == "" {
		entry.Harness = schema.HarnessClaudeCode
	}
	text := strings.ReplaceAll(c.Text, "INVALID", "\xff")
	entry.ContentPreview = &text
	for _, field := range []struct {
		value string
		into  **string
	}{{c.ToolInput, &entry.ToolInput}, {c.ToolOutput, &entry.ToolOutput}, {c.EntryID, &entry.EntryID}, {c.Extra, &entry.Extra}} {
		if field.value != "" {
			*field.into = &field.value
		}
	}
	return entry
}

type redactionFindingsFixture struct {
	Policy struct {
		Level    redact.RedactionLevel `yaml:"level"`
		Patterns []struct {
			ID          string          `yaml:"id"`
			Category    redact.Category `yaml:"category"`
			Pattern     string          `yaml:"pattern"`
			Replacement string          `yaml:"replacement"`
		} `yaml:"patterns"`
		DataHome string `yaml:"dataHome"`
	} `yaml:"policy"`
	WantOutput   string               `yaml:"wantOutput"`
	Parity       []findingsParityCase `yaml:"parity"`
	Uncovered    []findingsParityCase `yaml:"uncovered"`
	RefusedToday []findingsParityCase `yaml:"refusedToday"`
	Fragments    []string             `yaml:"fragments"`
}

func loadRedactionFindings(t *testing.T) redactionFindingsFixture {
	t.Helper()
	var fixture redactionFindingsFixture
	decoder := yaml.NewDecoder(bytes.NewReader(redactionFindingsYAML))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(redactionFindingsManifestYAML, "redaction findings")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range slices.Concat(fixture.Parity, fixture.Uncovered, fixture.RefusedToday) {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "redaction findings"); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func (f redactionFindingsFixture) policy() store.RedactionPolicy {
	var patterns []redact.UserPattern
	for _, p := range f.Policy.Patterns {
		patterns = append(patterns, redact.UserPattern{ID: p.ID, Category: p.Category, Pattern: p.Pattern, Replacement: p.Replacement})
	}
	return store.CurrentRedactionPolicy(f.Policy.Level, patterns, redact.XDGPaths{DataHome: f.Policy.DataHome})
}

// engines returns the recorder of the fixture policy, and a redactor of the
// same policy that the expected results come from.
func (f redactionFindingsFixture) engines(t *testing.T) (*push.FindingsRecorder, redact.Redactor) {
	t.Helper()
	policy := f.policy()
	recorder, err := push.NewFindingsRecorder(policy)
	if err != nil {
		t.Fatal(err)
	}
	redactor, err := redact.NewRedactor(policy.Level, policy.CustomPatterns, policy.XDG)
	if err != nil {
		t.Fatal(err)
	}
	return recorder, redactor
}

func recordsBySource(records []findings.Record) map[findings.Digest]findings.Record {
	stored := map[findings.Digest]findings.Record{}
	for _, record := range records {
		stored[record.Source] = record
	}
	return stored
}

// throughStorage writes and reads a record's document, so a rebuild uses what
// a store would hold.
func throughStorage(t *testing.T, records []findings.Record) (map[findings.Digest]findings.Record, []byte) {
	t.Helper()
	var documents []byte
	var back []findings.Record
	for _, record := range records {
		document, err := record.Encode()
		if err != nil {
			t.Fatal(err)
		}
		stored, err := findings.Decode(record.Source, record.Output, document)
		if err != nil {
			t.Fatal(err)
		}
		documents = append(documents, document...)
		back = append(back, stored)
	}
	return recordsBySource(back), documents
}

// requireParity proves that the recorder and a rebuild with no rules both give
// the bytes RedactEntries gives, and returns the recorder's result and the
// stored documents.
func requireParity(t *testing.T, recorder *push.FindingsRecorder, redactor redact.Redactor, entries []schema.SessionEntry) (push.RedactedEntries, []byte) {
	t.Helper()
	// This is what a publication redacts through.
	publication, err := redactchoice.NewRedactor(redactor, redactchoice.Set{})
	if err != nil {
		t.Fatal(err)
	}
	want, err := push.RedactEntries(publication, slices.Clone(entries))
	if err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	got, err := recorder.RedactEntries(entries, nil)
	if err != nil {
		t.Fatal(err)
	}
	if uncovered := uncoveredEntries(got.Records); len(uncovered) != 0 {
		t.Fatalf("the findings do not cover entries %v:\n%s", uncovered, before)
	}
	stored, documents := throughStorage(t, got.Records)
	rebuilt, err := push.RebuildEntries(projectionOf(got), entries, stored)
	if err != nil {
		t.Fatal(err)
	}
	for name, result := range map[string]push.RedactedEntries{"recorder": got, "rebuild": rebuilt} {
		if !reflect.DeepEqual(result.Entries, want) {
			gotJSON, _ := json.Marshal(result.Entries)
			wantJSON, _ := json.Marshal(want)
			t.Fatalf("the %s differs from RedactEntries:\n got %s\nwant %s", name, gotJSON, wantJSON)
		}
	}
	if rebuilt.Output != got.Output || rebuilt.Scanned != 0 || got.Scanned != len(got.Entries) {
		t.Fatalf("the rebuild read %d entries with rules and the recorder %d, and the outputs are %s and %s", rebuilt.Scanned, got.Scanned, rebuilt.Output, got.Output)
	}
	if after, _ := json.Marshal(entries); !bytes.Equal(after, before) {
		t.Fatal("the recorder changed the entries it was given")
	}
	return got, documents
}

// uncoveredEntries returns the positions of the entries findings cannot express.
func uncoveredEntries(records []findings.Record) []int {
	var uncovered []int
	for _, record := range records {
		if record.Uncovered {
			uncovered = append(uncovered, record.EntryIndex)
		}
	}
	return uncovered
}

// projectionOf returns what a store would hold for a result.
func projectionOf(result push.RedactedEntries) store.RedactedProjection {
	return store.RedactedProjection{SessionID: "findings-session", ChoicesDigest: store.NoRedactionChoices, OutputDigest: result.Output.String()}
}

func rulesOf(records []findings.Record) []string {
	var rules []string
	for _, record := range records {
		for _, field := range record.Fields {
			for _, f := range field.Findings {
				rules = append(rules, f.Rule)
			}
		}
	}
	slices.Sort(rules)
	return slices.Compact(rules)
}

func TestFindingsMatchRedactEntries(t *testing.T) {
	t.Parallel()
	fixture := loadRedactionFindings(t)
	recorder, redactor := fixture.engines(t)
	var all []schema.SessionEntry
	for _, c := range fixture.Parity {
		all = append(all, c.entry())
		t.Run(c.Name, func(t *testing.T) {
			got, documents := requireParity(t, recorder, redactor, []schema.SessionEntry{c.entry()})
			for _, rule := range c.Rules {
				if !slices.Contains(rulesOf(got.Records), rule) {
					t.Errorf("no finding of rule %q; the findings have %v", rule, rulesOf(got.Records))
				}
			}
			if len(c.Rules) == 0 && len(documents) != 0 {
				t.Errorf("an entry with nothing to redact stores %s", documents)
			}
			source, err := json.Marshal(c.entry())
			if err != nil {
				t.Fatal(err)
			}
			for _, text := range c.Absent {
				if !bytes.Contains(source, []byte(text)) {
					t.Fatalf("the entry does not hold %q, so its absence proves nothing", text)
				}
				if bytes.Contains(documents, []byte(text)) {
					t.Errorf("the findings hold the matched text %q: %s", text, documents)
				}
			}
		})
	}
	// Pi has its own redaction of the extra document.
	got, _ := requireParity(t, recorder, redactor, append(all, piFindingsEntries(t)...))
	if got.Output.String() != fixture.WantOutput {
		t.Errorf("the redacted output has digest %s, want %s; see wantOutput in the fixture before you change it", got.Output, fixture.WantOutput)
	}
	for _, c := range fixture.Uncovered {
		t.Run(c.Name, func(t *testing.T) {
			entries := []schema.SessionEntry{c.entry()}
			want, err := push.RedactEntries(redactor, slices.Clone(entries))
			if err != nil {
				t.Fatal(err)
			}
			got, err := recorder.RedactEntries(entries, nil)
			if err != nil || !reflect.DeepEqual(got.Entries, want) {
				t.Fatalf("the recorder returned %+v, %v; want what RedactEntries gives", got.Entries, err)
			}
			if !slices.Equal(uncoveredEntries(got.Records), []int{0}) || len(got.Records[0].Fields) != 0 {
				t.Fatalf("records %+v, want one that is uncovered and has no findings", got.Records)
			}
			stored, _ := throughStorage(t, got.Records)
			if _, err := push.RebuildEntries(projectionOf(got), entries, stored); !errors.Is(err, push.ErrFindingsMissing) {
				t.Fatalf("a rebuild of the entry = %v, want ErrFindingsMissing", err)
			}
			again, err := recorder.RedactEntries(entries, stored)
			if err != nil || again.Scanned != 1 || !reflect.DeepEqual(again, got) {
				t.Fatalf("the recorder with the stored record returned %+v, %v; want the rules to read the entry again", again, err)
			}
		})
	}
	for _, c := range fixture.RefusedToday {
		t.Run(c.Name, func(t *testing.T) {
			entries := []schema.SessionEntry{c.entry()}
			if _, err := push.RedactEntries(redactor, slices.Clone(entries)); err == nil {
				t.Fatal("RedactEntries accepts the entry")
			}
			if got, err := recorder.RedactEntries(entries, nil); err == nil || !reflect.DeepEqual(got, push.RedactedEntries{}) {
				t.Fatalf("the recorder returned %+v, %v; want nothing and an error", got, err)
			}
		})
	}
}

// TestFindingsMatchRedactEntriesOnStoredExtras runs the extra documents that
// other publication tests use.
func TestFindingsMatchRedactEntriesOnStoredExtras(t *testing.T) {
	t.Parallel()
	recorder, redactor := loadRedactionFindings(t).engines(t)
	for _, c := range loadEntryExtraRedactionCases(t) {
		if c.Refused {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			requireParity(t, recorder, redactor, []schema.SessionEntry{findingsParityCase{Harness: c.Harness, Extra: c.Extra}.entry()})
		})
	}
}

// piFindingsEntries returns Pi entries with something to redact in the metadata
// and the namespace.
func piFindingsEntries(t *testing.T) []schema.SessionEntry {
	t.Helper()
	entries, err := piOutboundEntries(`{"note":"by <carol@example.test>","cwd":"/home/example/dev","list":["zebra1",7]}`)
	if err != nil {
		t.Fatal(err)
	}
	extra, _, err := ingest.DecodePiExtra(entries[1].Extra)
	if err != nil {
		t.Fatal(err)
	}
	namespace := "tools for alice@example.test"
	extra.Namespace = &namespace
	if entries[1].Extra, err = ingest.EncodePiExtra(extra); err != nil {
		t.Fatal(err)
	}
	return entries
}

// TestFindingsMatchRedactEntriesOfPi covers the one provider whose extra
// document has its own redaction.
func TestFindingsMatchRedactEntriesOfPi(t *testing.T) {
	t.Parallel()
	recorder, redactor := loadRedactionFindings(t).engines(t)
	got, documents := requireParity(t, recorder, redactor, piFindingsEntries(t))
	for _, rule := range []string{"email", "example-first", "unix_home_path"} {
		if !slices.Contains(rulesOf(got.Records), rule) {
			t.Errorf("no finding of rule %q; the findings have %v", rule, rulesOf(got.Records))
		}
	}
	if bytes.Contains(documents, []byte("example.test")) {
		t.Errorf("the findings hold matched text: %s", documents)
	}
}

// TestFindingsOfGeneratedEntries joins texts that upset one another at random
// and proves the same parity on each entry. The seed is fixed.
func TestFindingsOfGeneratedEntries(t *testing.T) {
	t.Parallel()
	fixture := loadRedactionFindings(t)
	recorder, redactor := fixture.engines(t)
	random := rand.New(rand.NewSource(1))
	text := func() string {
		var out strings.Builder
		for range 1 + random.Intn(6) {
			out.WriteString(fixture.Fragments[random.Intn(len(fixture.Fragments))])
		}
		return out.String()
	}
	keys := []string{"note", "password", "url", "token", "Authorization", "kind", "cost"}
	var value func(depth int) any
	value = func(depth int) any {
		switch kind := random.Intn(6); {
		case kind == 0 && depth < 3:
			object := map[string]any{}
			for range random.Intn(4) {
				object[keys[random.Intn(len(keys))]] = value(depth + 1)
			}
			return object
		case kind == 1 && depth < 3:
			return []any{value(depth + 1), value(depth + 1)}
		case kind == 2 && depth < 3:
			nested, err := json.Marshal(value(depth + 1))
			if err != nil {
				t.Fatal(err)
			}
			return string(nested)
		case kind == 3:
			return random.Float64()
		default:
			return text()
		}
	}
	checked, refused := 0, 0
	for i := range 150 {
		c := findingsParityCase{Text: text(), ToolInput: text(), ToolOutput: text()}
		if i%3 != 0 {
			object := map[string]any{}
			for _, key := range []string{keys[random.Intn(len(keys))], "more"} {
				object[key] = value(1)
			}
			if i%3 == 1 {
				object["model_id"] = "example-model"
			}
			extra, err := json.Marshal(object)
			if err != nil {
				t.Fatal(err)
			}
			c.Extra = string(extra)
		}
		entries := []schema.SessionEntry{c.entry()}
		if _, err := push.RedactEntries(redactor, slices.Clone(entries)); err != nil {
			refused++
			continue
		}
		checked++
		requireParity(t, recorder, redactor, entries)
	}
	t.Logf("%d entries checked, %d that RedactEntries refuses", checked, refused)
	if checked < 100 {
		t.Fatalf("only %d of the generated entries can be published", checked)
	}
}

// TestFindingsNameEveryStringOfAnEntry fails when schema.SessionEntry gets a
// string that the recorder does not read.
func TestFindingsNameEveryStringOfAnEntry(t *testing.T) {
	t.Parallel()
	recorder, redactor := loadRedactionFindings(t).engines(t)
	value := reflect.New(reflect.TypeFor[schema.SessionEntry]()).Elem()
	strings := 0
	var fill func(value reflect.Value, name string)
	fill = func(value reflect.Value, name string) {
		switch value.Kind() {
		case reflect.Pointer:
			value.Set(reflect.New(value.Type().Elem()))
			fill(value.Elem(), name)
		case reflect.Struct:
			for i := range value.NumField() {
				fill(value.Field(i), name+"."+value.Type().Field(i).Name)
			}
		case reflect.String:
			strings++
			// A rule of Peasant's own redacts it in every string.
			value.SetString("zebra@example.test")
			if name == "entry.Extra" {
				value.SetString(`{"a":"zebra@example.test"}`)
			}
		case reflect.Bool, reflect.Int, reflect.Int64:
		default:
			t.Fatalf("%s is a %s; decide how the recorder reads it", name, value.Kind())
		}
	}
	fill(value, "entry")
	entry := value.Interface().(schema.SessionEntry)
	got, _ := requireParity(t, recorder, redactor, []schema.SessionEntry{entry})
	if fields := len(got.Records[0].Fields); fields != strings {
		t.Fatalf("the findings name %d strings of an entry, and the type has %d; add the string to rewriteEntry", fields, strings)
	}
}

// TestFindingsOfAGrowingSession proves that the rules read only what is new.
func TestFindingsOfAGrowingSession(t *testing.T) {
	t.Parallel()
	fixture := loadRedactionFindings(t)
	recorder, _ := fixture.engines(t)
	var entries []schema.SessionEntry
	for i, c := range fixture.Parity {
		entry := c.entry()
		entry.EntryIndex = i
		entries = append(entries, entry)
	}
	first, err := recorder.RedactEntries(entries[1:], nil)
	if err != nil {
		t.Fatal(err)
	}
	// The new entry goes first, so every other entry also moves.
	grown, err := recorder.RedactEntries(entries, recordsBySource(first.Records))
	if err != nil {
		t.Fatal(err)
	}
	whole, err := recorder.RedactEntries(entries, nil)
	if err != nil {
		t.Fatal(err)
	}
	if grown.Scanned != 1 || whole.Scanned != len(entries) {
		t.Fatalf("the rules read %d entries after one was added, and %d from scratch; want 1 and %d", grown.Scanned, whole.Scanned, len(entries))
	}
	if !reflect.DeepEqual(grown.Entries, whole.Entries) || grown.Output != whole.Output {
		t.Fatal("a session redacted in two steps differs from one redacted at once")
	}
}

func TestRebuildRefuses(t *testing.T) {
	t.Parallel()
	fixture := loadRedactionFindings(t)
	recorder, _ := fixture.engines(t)
	entries := []schema.SessionEntry{fixture.Parity[0].entry(), fixture.Parity[1].entry()}
	result, err := recorder.RedactEntries(entries, nil)
	if err != nil {
		t.Fatal(err)
	}
	projection := projectionOf(result)
	requireRefused := func(t *testing.T, stored []findings.Record, want error) {
		t.Helper()
		got, err := push.RebuildEntries(projection, entries, recordsBySource(stored))
		if !errors.Is(err, want) || !reflect.DeepEqual(got, push.RedactedEntries{}) {
			t.Fatalf("RebuildEntries = %+v, %v; want nothing and %v", got, err, want)
		}
		if strings.Contains(err.Error(), "example.test") {
			t.Fatalf("the refusal repeats the entry: %v", err)
		}
	}
	damaged := func(change func(*findings.Record)) []findings.Record {
		records := slices.Clone(result.Records)
		records[1].Fields = slices.Clone(records[1].Fields)
		change(&records[1])
		return records
	}
	t.Run("missing-record", func(t *testing.T) { requireRefused(t, result.Records[:1], push.ErrFindingsMissing) })
	t.Run("lost-findings", func(t *testing.T) {
		requireRefused(t, damaged(func(r *findings.Record) { r.Fields = nil }), push.ErrFindingsMismatch)
	})
	t.Run("moved-finding", func(t *testing.T) {
		requireRefused(t, damaged(func(r *findings.Record) {
			list := slices.Clone(r.Fields[0].Findings)
			list[0].Offset++
			r.Fields[0].Findings = list
		}), push.ErrFindingsMismatch)
	})
	t.Run("finding-outside-the-text", func(t *testing.T) {
		requireRefused(t, damaged(func(r *findings.Record) {
			list := slices.Clone(r.Fields[0].Findings)
			list[0].Length = 1 << 20
			r.Fields[0].Findings = list
		}), push.ErrFindingsMismatch)
	})
	t.Run("changed-output-digest", func(t *testing.T) {
		requireRefused(t, damaged(func(r *findings.Record) { r.Output[0]++ }), push.ErrFindingsMismatch)
	})
	t.Run("other-whole-output", func(t *testing.T) {
		other := entries
		defer func() { entries = other }()
		entries = []schema.SessionEntry{entries[1], entries[0]}
		requireRefused(t, result.Records, push.ErrFindingsMismatch)
	})
	chosen := projection
	chosen.ChoicesDigest = strings.Repeat("a", 64)
	if got, err := push.RebuildEntries(chosen, entries, recordsBySource(result.Records)); err == nil || got.Entries != nil {
		t.Fatalf("a rebuild ignores the choices a projection was made with: %v", err)
	}
	// With the rules at hand a damaged record is still a refusal, so damage is
	// never repaired without a word.
	if _, err := recorder.RedactEntries(entries, recordsBySource(damaged(func(r *findings.Record) { r.Fields = nil }))); !errors.Is(err, push.ErrFindingsMismatch) {
		t.Fatalf("the recorder accepts a damaged record: %v", err)
	}
}

// TestChoicesApplyOnTopOfFindings proves that a person can keep one match, or
// hide a text no rule found, without running the rules again.
func TestChoicesApplyOnTopOfFindings(t *testing.T) {
	t.Parallel()
	fixture := loadRedactionFindings(t)
	recorder, redactor := fixture.engines(t)
	index := slices.IndexFunc(fixture.Parity, func(c findingsParityCase) bool { return c.Name == "overlapping-matches" })
	entry := fixture.Parity[index].entry()
	result, err := recorder.RedactEntries([]schema.SessionEntry{entry}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := throughStorage(t, result.Records)
	list := stored[result.Records[0].Source].FindingsOf("contentPreview")
	matches := redactor.Detect(*entry.ContentPreview)
	if len(list) != len(matches) || len(list) < 2 {
		t.Fatalf("%d findings for %d matches; this case needs two or more", len(list), len(matches))
	}
	ids := map[string]bool{}
	for i, finding := range list {
		id := finding.ID("contentPreview")
		ids[id] = true
		kept := slices.DeleteFunc(slices.Clone(list), func(f findings.Finding) bool { return f.ID("contentPreview") == id })
		got, err := findings.Apply(*entry.ContentPreview, kept)
		if err != nil {
			t.Fatal(err)
		}
		if want := redactor.Redact(*entry.ContentPreview, slices.Delete(slices.Clone(matches), i, i+1)); got != want {
			t.Errorf("without finding %d the text is %q, and the engine gives %q", i, got, want)
		}
	}
	if len(ids) != len(list) {
		t.Errorf("%d findings have %d identities", len(list), len(ids))
	}
	own := findings.Finding{Span: findings.Span{Offset: strings.Index(*entry.ContentPreview, "and"), Length: 3}, Rule: "chosen", Literals: []string{"<HIDDEN>"}}
	got, err := findings.Apply(*entry.ContentPreview, append(slices.Clone(list), own))
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(*result.Entries[0].ContentPreview, "and", "<HIDDEN>", 1); got != want {
		t.Errorf("with an added finding the text is %q, want %q", got, want)
	}
}

// TestFindingIdentityAcrossPolicies proves that a choice about one finding can
// be found again after the policy changed: the entry's source digest and the
// finding's ID are the same as long as the match is.
func TestFindingIdentityAcrossPolicies(t *testing.T) {
	t.Parallel()
	fixture := loadRedactionFindings(t)
	recorder, _ := fixture.engines(t)
	policy := fixture.policy()
	for i := range policy.CustomPatterns {
		policy.CustomPatterns[i].Replacement = "<OTHER>"
	}
	policy.CustomPatterns = append(policy.CustomPatterns, redact.UserPattern{ID: "example-added", Category: redact.CategoryPII, Pattern: "today", Replacement: "<DAY>"})
	other, err := push.NewFindingsRecorder(policy)
	if err != nil {
		t.Fatal(err)
	}
	identities := func(recorder *push.FindingsRecorder, entry schema.SessionEntry) map[string]bool {
		result, err := recorder.RedactEntries([]schema.SessionEntry{entry}, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids := map[string]bool{}
		for _, field := range result.Records[0].Fields {
			for _, f := range field.Findings {
				if f.Rule != "example-added" {
					ids[result.Records[0].Source.String()+" "+f.ID(field.Name)] = true
				}
			}
		}
		return ids
	}
	for _, name := range []string{"match-in-every-text-field", "overlapping-matches", "replacement-that-keeps-a-part-of-the-match", "extra-path-written-twice"} {
		entry := fixture.Parity[slices.IndexFunc(fixture.Parity, func(c findingsParityCase) bool { return c.Name == name })].entry()
		before, after := identities(recorder, entry), identities(other, entry)
		if len(before) == 0 || !reflect.DeepEqual(before, after) {
			t.Errorf("%s: the findings have identities %v under one policy and %v under another", name, before, after)
		}
	}
}

func TestNewFindingsRecorderRefuses(t *testing.T) {
	t.Parallel()
	policy := loadRedactionFindings(t).policy()
	maximum, otherRules, otherEngine, badPattern := policy, policy, policy, policy
	maximum.Level = redact.Maximum
	otherRules.RuleSetVersion = "0.0.1"
	otherEngine.EngineIdentity = string(redact.AllEngines()[0])
	if otherEngine.EngineIdentity == policy.EngineIdentity {
		otherEngine.EngineIdentity = string(redact.AllEngines()[1])
	}
	badPattern.CustomPatterns = []redact.UserPattern{{ID: "bad", Category: redact.CategoryPII, Pattern: "("}}
	for name, refused := range map[string]store.RedactionPolicy{"maximum level": maximum, "other rules": otherRules, "other engine": otherEngine, "bad pattern": badPattern} {
		if recorder, err := push.NewFindingsRecorder(refused); err == nil || recorder != nil {
			t.Errorf("%s: the recorder is built", name)
		}
	}
}
