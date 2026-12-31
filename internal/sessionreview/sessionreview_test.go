package sessionreview_test

import (
	"bytes"
	_ "embed"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/sessionreview"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/detectors.yaml
var detectorsYAML []byte

//go:embed testdata/detectors.manifest.yaml
var detectorsManifestYAML []byte

type detectorEntry struct {
	Role       string `yaml:"role"`
	Text       string `yaml:"text"`
	Output     string `yaml:"output"`
	ToolCallID string `yaml:"toolCallId"`
	ToolInput  string `yaml:"toolInput"`
	ToolKind   string `yaml:"toolKind"`
	IsError    bool   `yaml:"isError"`
}

type detectorWant struct {
	Kind     string `yaml:"kind"`
	Entry    int    `yaml:"entry"`
	Role     string `yaml:"role"`
	Rule     string `yaml:"rule"`
	Preview  string `yaml:"preview"`
	Advisory bool   `yaml:"advisory"`
	// Entries lists every entry the value is in. Absent means Entry alone.
	Entries []int `yaml:"entries"`
}

type detectorCase struct {
	Name        string          `yaml:"name"`
	OwnerEmails []string        `yaml:"ownerEmails"`
	Entries     []detectorEntry `yaml:"entries"`
	Want        []detectorWant  `yaml:"want"`
	// WantClean, when set, asserts whether the findings leave the session clean.
	WantClean *bool `yaml:"wantClean"`
}

type detectorsFixture struct {
	Advisory []struct {
		Kind     string `yaml:"kind"`
		Rule     string `yaml:"rule"`
		Advisory bool   `yaml:"advisory"`
	} `yaml:"advisory"`
	ClosedLists struct {
		FindingKinds                   []string `yaml:"findingKinds"`
		CredentialFileNames            []string `yaml:"credentialFileNames"`
		CredentialFileNamePrefixes     []string `yaml:"credentialFileNamePrefixes"`
		CredentialFileTemplateSuffixes []string `yaml:"credentialFileTemplateSuffixes"`
		CredentialFilePaths            []string `yaml:"credentialFilePaths"`
		PasswordNameSuffixes           []string `yaml:"passwordNameSuffixes"`
		InlinePasswordCommands         []string `yaml:"inlinePasswordCommands"`
		AdvisoryResidueRules           []string `yaml:"advisoryResidueRules"`
		ShareableHosts                 []string `yaml:"shareableHosts"`
	} `yaml:"closedLists"`
	Cases []detectorCase `yaml:"cases"`
}

func loadDetectorsFixture(t *testing.T) detectorsFixture {
	t.Helper()
	var fixture detectorsFixture
	decoder := yaml.NewDecoder(bytes.NewReader(detectorsYAML))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatalf("decode detectors.yaml: %v", err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(detectorsManifestYAML, "detectors")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "detectors"); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func standardRedactor(t *testing.T) redact.Redactor {
	t.Helper()
	r, err := redact.NewRedactor(redact.RedactionLevel("standard"), nil, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func entriesOf(c detectorCase) []schema.SessionEntry {
	entries := make([]schema.SessionEntry, len(c.Entries))
	for i, e := range c.Entries {
		entry := schema.SessionEntry{EntryIndex: i, Role: schema.Role(e.Role), IsError: e.IsError}
		if e.Text != "" {
			entry.ContentPreview = &c.Entries[i].Text
		}
		if e.Output != "" {
			entry.ToolOutput = &c.Entries[i].Output
		}
		if e.ToolCallID != "" {
			entry.ToolCallID = &c.Entries[i].ToolCallID
		}
		if e.ToolInput != "" {
			entry.ToolInput = &c.Entries[i].ToolInput
		}
		if e.ToolKind != "" {
			kind := schema.ToolCallKind(e.ToolKind)
			entry.ToolKind = &kind
		}
		entries[i] = entry
	}
	return entries
}

// reviewRedacted reads entries the way a check does: after redaction.
func reviewRedacted(t *testing.T, entries []schema.SessionEntry, opts sessionreview.Options) *sessionreview.Reviewer {
	t.Helper()
	r := standardRedactor(t)
	redacted := func(text *string) *string {
		if text == nil {
			return nil
		}
		out := r.RedactText(*text)
		return &out
	}
	for i := range entries {
		entries[i].ContentPreview = redacted(entries[i].ContentPreview)
		entries[i].ToolInput = redacted(entries[i].ToolInput)
		entries[i].ToolOutput = redacted(entries[i].ToolOutput)
	}
	reviewer := sessionreview.NewReviewer(opts)
	reviewer.Entries(entries)
	return reviewer
}

func entryIndexes(places []sessionreview.Place) []int {
	indexes := make([]int, len(places))
	for i, place := range places {
		indexes[i] = place.EntryIndex
	}
	return indexes
}

func TestReviewDetectors(t *testing.T) {
	t.Parallel()
	for _, tc := range loadDetectorsFixture(t).Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			got := reviewRedacted(t, entriesOf(tc), sessionreview.Options{OwnerEmails: tc.OwnerEmails}).Findings()
			if tc.Name == "preview_max_length" {
				if len(got) != len(tc.Entries) {
					t.Fatalf("findings = %+v, want one per entry", got)
				}
				for _, finding := range got {
					if len(finding.Preview) > redact.PreviewMaxLength {
						t.Errorf("preview %q is %d bytes, over %d", finding.Preview, len(finding.Preview), redact.PreviewMaxLength)
					}
				}
				return
			}
			if tc.WantClean != nil && sessionreview.Blocking(got) == *tc.WantClean {
				t.Errorf("Blocking = %v, want clean = %v: %+v", sessionreview.Blocking(got), *tc.WantClean, got)
			}
			if len(got) != len(tc.Want) {
				t.Fatalf("findings = %+v, want %+v", got, tc.Want)
			}
			for i, want := range tc.Want {
				finding := got[i]
				wantEntries := want.Entries
				if wantEntries == nil {
					wantEntries = []int{want.Entry}
				}
				if string(finding.Kind) != want.Kind || finding.Rule != want.Rule || finding.Preview != want.Preview || finding.Advisory != want.Advisory ||
					string(finding.Places[0].Role) != want.Role || !slices.Equal(entryIndexes(finding.Places), wantEntries) {
					t.Errorf("finding %d = %+v, want %+v", i, finding, want)
				}
			}
		})
	}
}

// TestFindingKindClosedSet pins the kinds and the constructor (case
// finding_kind_closed_set).
func TestFindingKindClosedSet(t *testing.T) {
	t.Parallel()
	fixture := loadDetectorsFixture(t)
	got := make([]string, 0, len(sessionreview.AllFindingKinds))
	for _, kind := range sessionreview.AllFindingKinds {
		got = append(got, string(kind))
		if _, err := sessionreview.NewFindingKind(string(kind)); err != nil {
			t.Errorf("NewFindingKind(%q): %v", kind, err)
		}
	}
	if !slices.Equal(got, fixture.ClosedLists.FindingKinds) {
		t.Errorf("AllFindingKinds = %v, want %v", got, fixture.ClosedLists.FindingKinds)
	}
	if _, err := sessionreview.NewFindingKind("x"); err == nil {
		t.Error(`NewFindingKind("x") accepted an unknown kind`)
	}
}

func TestDetectorClosedLists(t *testing.T) {
	t.Parallel()
	fixture := loadDetectorsFixture(t)
	if !slices.Equal(sessionreview.CredentialFileNames, fixture.ClosedLists.CredentialFileNames) {
		t.Errorf("CredentialFileNames = %v", sessionreview.CredentialFileNames)
	}
	for name, pair := range map[string][2][]string{
		"CredentialFileNamePrefixes":     {sessionreview.CredentialFileNamePrefixes, fixture.ClosedLists.CredentialFileNamePrefixes},
		"CredentialFileTemplateSuffixes": {sessionreview.CredentialFileTemplateSuffixes, fixture.ClosedLists.CredentialFileTemplateSuffixes},
		"CredentialFilePaths":            {sessionreview.CredentialFilePaths, fixture.ClosedLists.CredentialFilePaths},
		"PasswordNameSuffixes":           {sessionreview.PasswordNameSuffixes, fixture.ClosedLists.PasswordNameSuffixes},
		"InlinePasswordCommands":         {sessionreview.InlinePasswordCommands, fixture.ClosedLists.InlinePasswordCommands},
		"AdvisoryResidueRules":           {sessionreview.AdvisoryResidueRules, fixture.ClosedLists.AdvisoryResidueRules},
	} {
		if !slices.Equal(pair[0], pair[1]) {
			t.Errorf("%s = %v, want %v", name, pair[0], pair[1])
		}
	}
	hosts := make([]string, 0, len(sessionreview.ShareableHosts))
	for _, host := range sessionreview.ShareableHosts {
		hosts = append(hosts, host.Host)
	}
	if !slices.Equal(hosts, fixture.ClosedLists.ShareableHosts) {
		t.Errorf("ShareableHosts = %v", hosts)
	}
	// Each host of the closed list is exercised by the per-host case.
	var perHost detectorCase
	for _, c := range fixture.Cases {
		if c.Name == "shareable_link_each_host" {
			perHost = c
		}
	}
	for _, host := range hosts {
		if !slices.ContainsFunc(perHost.Entries, func(e detectorEntry) bool { return strings.Contains(e.Text, host) }) {
			t.Errorf("no shareable_link_each_host entry for host %q", host)
		}
	}
}

// TestAdvisoryClassification pins which findings are advisory: an allowlisted
// residue rule only, so an unknown rule blocks.
func TestAdvisoryClassification(t *testing.T) {
	t.Parallel()
	fixture := loadDetectorsFixture(t)
	if len(fixture.Advisory) == 0 {
		t.Fatal("no advisory classification cases")
	}
	for _, c := range fixture.Advisory {
		if got := sessionreview.Advisory(sessionreview.FindingKind(c.Kind), c.Rule); got != c.Advisory {
			t.Errorf("Advisory(%s, %q) = %v, want %v", c.Kind, c.Rule, got, c.Advisory)
		}
	}
}
