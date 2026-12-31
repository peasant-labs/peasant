package findings_test

import (
	"bytes"
	_ "embed"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/redact"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/findings.yaml
var findingsYAML []byte

//go:embed testdata/findings.manifest.yaml
var findingsManifestYAML []byte

type fixtureFinding struct {
	Offset   int      `yaml:"offset"`
	Length   int      `yaml:"length"`
	Rule     string   `yaml:"rule"`
	Literals []string `yaml:"literals"`
	Captures [][2]int `yaml:"captures"`
}

type findingsFixture struct {
	Apply []struct {
		Name      string           `yaml:"name"`
		Source    string           `yaml:"source"`
		Findings  []fixtureFinding `yaml:"findings"`
		LeaveOut  []int            `yaml:"leaveOut"`
		Want      string           `yaml:"want"`
		WantError string           `yaml:"wantError"`
	} `yaml:"apply"`
	Compose []struct {
		Name   string           `yaml:"name"`
		Source string           `yaml:"source"`
		First  []fixtureFinding `yaml:"first"`
		Second []fixtureFinding `yaml:"second"`
		Want   string           `yaml:"want"`
	} `yaml:"compose"`
	RefusedDocuments []struct {
		Name      string `yaml:"name"`
		Document  string `yaml:"document"`
		WantError string `yaml:"wantError"`
	} `yaml:"refusedDocuments"`
}

func decodeStrict(t *testing.T, data []byte, into any) {
	t.Helper()
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(into); err != nil {
		t.Fatal(err)
	}
}

func loadFindingsFixture(t *testing.T) findingsFixture {
	t.Helper()
	var fixture findingsFixture
	decodeStrict(t, findingsYAML, &fixture)
	var manifest struct {
		RequiredNames []string `yaml:"requiredNames"`
	}
	decodeStrict(t, findingsManifestYAML, &manifest)
	var names []string
	for _, c := range fixture.Apply {
		names = append(names, c.Name)
	}
	for _, c := range fixture.Compose {
		names = append(names, c.Name)
	}
	for _, c := range fixture.RefusedDocuments {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, manifest.RequiredNames) {
		t.Fatalf("cases %v differ from the required names %v", names, manifest.RequiredNames)
	}
	return fixture
}

func findingsOf(list []fixtureFinding) []findings.Finding {
	var out []findings.Finding
	for _, f := range list {
		finding := findings.Finding{Span: findings.Span{Offset: f.Offset, Length: f.Length}, Rule: f.Rule, Category: redact.CategoryPII, Literals: f.Literals}
		for _, capture := range f.Captures {
			finding.Captures = append(finding.Captures, findings.Span{Offset: capture[0], Length: capture[1]})
		}
		out = append(out, finding)
	}
	return out
}

func TestApply(t *testing.T) {
	t.Parallel()
	for _, c := range loadFindingsFixture(t).Apply {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			var list []findings.Finding
			for i, f := range findingsOf(c.Findings) {
				if !slices.Contains(c.LeaveOut, i) {
					list = append(list, f)
				}
			}
			got, err := findings.Apply(c.Source, list)
			if c.WantError != "" {
				if !errors.Is(err, findings.ErrInvalid) || !strings.Contains(err.Error(), c.WantError) || got != "" {
					t.Fatalf("Apply = %q, %v; want no text and an error with %q", got, err, c.WantError)
				}
				return
			}
			if err != nil || got != c.Want {
				t.Fatalf("Apply = %q, %v; want %q", got, err, c.Want)
			}
			applied := findings.Applied(list)
			if got, err := findings.Apply(c.Source, applied); err != nil || got != c.Want {
				t.Errorf("Apply of the applied findings = %q, %v; want %q", got, err, c.Want)
			}
			for i := 1; i < len(applied); i++ {
				if applied[i].Offset < applied[i-1].Offset+applied[i-1].Length {
					t.Errorf("finding %d of the applied ones starts inside the one before it", i)
				}
			}
			record := findings.Record{Fields: []findings.Field{{Name: "toolOutput", Findings: list}}}
			if len(list) == 0 {
				record.Fields = nil
			}
			document, err := record.Encode()
			if err != nil {
				t.Fatal(err)
			}
			back, err := findings.Decode(record.Source, record.Output, document)
			if err != nil || !reflect.DeepEqual(back, record) {
				t.Fatalf("the findings read back as %+v, %v; want %+v", back, err, record)
			}
		})
	}
}

func TestCompose(t *testing.T) {
	t.Parallel()
	for _, c := range loadFindingsFixture(t).Compose {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			first, second := findingsOf(c.First), findingsOf(c.Second)
			between, err := findings.Apply(c.Source, first)
			if err != nil {
				t.Fatal(err)
			}
			if twice, err := findings.Apply(between, second); err != nil || twice != c.Want {
				t.Fatalf("the two passes give %q, %v; want %q", twice, err, c.Want)
			}
			composed, err := findings.Compose(c.Source, first, second)
			if err != nil {
				t.Fatal(err)
			}
			if once, err := findings.Apply(c.Source, composed); err != nil || once != c.Want {
				t.Fatalf("the composed findings %+v give %q, %v; want %q", composed, once, err, c.Want)
			}
		})
	}
}

func TestDecodeRefuses(t *testing.T) {
	t.Parallel()
	for _, c := range loadFindingsFixture(t).RefusedDocuments {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			_, err := findings.Decode(findings.Digest{}, findings.Digest{}, []byte(c.Document))
			if !errors.Is(err, findings.ErrInvalid) || !strings.Contains(err.Error(), c.WantError) {
				t.Fatalf("Decode = %v, want an error with %q", err, c.WantError)
			}
			if strings.Contains(err.Error(), "findings-sentinel") {
				t.Fatalf("the refusal repeats the document: %v", err)
			}
		})
	}
}

// TestFindingID proves that each part of the identity counts and nothing else
// does.
func TestFindingID(t *testing.T) {
	t.Parallel()
	base := findings.Finding{Span: findings.Span{Offset: 3, Length: 4}, Rule: "email", Literals: []string{"<EMAIL>"}}
	same := base
	same.Literals = []string{"<OTHER>"}
	if base.ID("toolOutput") != same.ID("toolOutput") {
		t.Error("the replacement changes the identity of a finding")
	}
	moved, longer, other := base, base, base
	moved.Offset, longer.Length, other.Rule = 4, 5, "phone"
	ids := []string{base.ID("toolOutput"), base.ID("toolInput"), moved.ID("toolOutput"), longer.ID("toolOutput"), other.ID("toolOutput")}
	slices.Sort(ids)
	if len(slices.Compact(ids)) != 5 {
		t.Errorf("two different findings share an identity: %v", ids)
	}
}
