package onboarding_test

import (
	_ "embed"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/onboarding"
)

//go:embed testdata/setup_model.yaml
var setupModelData []byte

type setupOptionFixture struct {
	Value       string `yaml:"value"`
	Label       string `yaml:"label"`
	Description string `yaml:"description"`
}

type setupFieldFixture struct {
	Key         string               `yaml:"key"`
	Kind        string               `yaml:"kind"`
	Label       string               `yaml:"label"`
	Description string               `yaml:"description"`
	Path        []string             `yaml:"path"`
	Options     []setupOptionFixture `yaml:"options"`
	Example     struct {
		Before string `yaml:"before"`
		After  string `yaml:"after"`
	} `yaml:"example"`
}

type setupStopFixture struct {
	Key    string              `yaml:"key"`
	Kind   string              `yaml:"kind"`
	Title  string              `yaml:"title"`
	Fields []setupFieldFixture `yaml:"fields"`
}

type setupCase struct {
	Name           string `yaml:"name"`
	Connected      bool   `yaml:"connected"`
	ClaudeSessions bool   `yaml:"claudeSessions"`
	// ClaudeInstalled is a computer with a Claude Code folder.
	ClaudeInstalled bool     `yaml:"claudeInstalled"`
	Scan            string   `yaml:"scan"`
	Fields          []string `yaml:"fields"`
}

type setupDocument struct {
	RequiredNames []string           `yaml:"requiredNames"`
	Stops         []setupStopFixture `yaml:"stops"`
	Forbidden     []string           `yaml:"forbidden"`
	Cases         []setupCase        `yaml:"cases"`
}

func loadSetupDocument(t *testing.T) setupDocument {
	t.Helper()
	var document setupDocument
	decodeFixture(t, "setup_model.yaml", setupModelData, &document)
	names := make([]string, len(document.Cases))
	for i, row := range document.Cases {
		names[i] = row.Name
	}
	requireNames(t, document.RequiredNames, names)
	return document
}

func TestSetupModelStopsAndWords(t *testing.T) {
	t.Parallel()
	document := loadSetupDocument(t)
	model := onboarding.BuildSetupModel()
	if model.Scope != onboarding.ScopeFull {
		t.Fatalf("scope = %s, want full", model.Scope)
	}
	if model.ImportsOnSave() {
		t.Error("the setup model starts an import on save; choosing first sessions does that")
	}
	if len(model.ConnectOffers()) != 0 {
		t.Error("the setup model offers a login between stops; step 1 is the only place that asks")
	}
	got := make([]setupStopFixture, len(model.Stops))
	for i, stop := range model.Stops {
		got[i] = setupStopFixture{Key: stop.Key.String(), Kind: stop.Key.Kind().String(), Title: stop.Title}
		for _, field := range stop.Fields {
			row := setupFieldFixture{
				Key: field.Key().String(), Kind: field.Kind().String(), Label: field.Label(),
				Description: field.Description(), Path: field.YAMLPath(),
			}
			for _, option := range field.Options() {
				row.Options = append(row.Options, setupOptionFixture(option))
			}
			lines, err := field.Example(onboarding.WriteContext{})
			if err != nil {
				t.Fatalf("example of %s: %v", field.Key(), err)
			}
			for _, line := range lines {
				switch line.Kind {
				case onboarding.ExampleLineBefore:
					row.Example.Before += line.Text
				case onboarding.ExampleLineAfter:
					row.Example.After += line.Text
				default:
					t.Errorf("example of %s has a %s line; it is one before and one after", field.Key(), line.Kind)
				}
			}
			got[i].Fields = append(got[i].Fields, row)
		}
	}
	if err := yamlEqual(got, document.Stops); err != nil {
		t.Error(err)
	}
}

func TestSetupModelUsesNoForbiddenWord(t *testing.T) {
	t.Parallel()
	document := loadSetupDocument(t)
	words := []string{
		onboarding.SetupWelcomeTitle, onboarding.SetupWelcomeLead, onboarding.SetupWelcomeLocal,
		onboarding.SetupNoSessionsTitle, onboarding.SetupNoSessionsBody,
	}
	for _, stop := range onboarding.BuildSetupModel().Stops {
		words = append(words, stop.Title, stop.Guide.Intro)
		words = append(words, stop.Guide.Hints...)
		for _, field := range stop.Fields {
			words = append(words, field.Label(), field.Description())
			for _, option := range field.Options() {
				words = append(words, option.Label, option.Description)
			}
		}
	}
	for _, text := range words {
		for _, forbidden := range document.Forbidden {
			if strings.Contains(strings.ToLower(text), strings.ToLower(forbidden)) {
				t.Errorf("%q says %q", text, forbidden)
			}
		}
	}
}

func TestSetupModelVisibleFields(t *testing.T) {
	t.Parallel()
	document := loadSetupDocument(t)
	model := onboarding.BuildSetupModel()
	for _, row := range document.Cases {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			scan, err := onboarding.NewScanState(row.Scan)
			if err != nil {
				t.Fatal(err)
			}
			context := onboarding.WriteContext{
				Config: config.BaseConfig(), VillageConnected: row.Connected,
				LoginAvailable: true, ClaudeSessions: row.ClaudeSessions,
				ClaudeInstalled: row.ClaudeInstalled, ScanState: scan,
			}
			var got []string
			for _, field := range model.Fields() {
				if _, hidden := model.HiddenBecause(field, context); !hidden {
					got = append(got, field.Key().String())
				}
			}
			if !slices.Equal(got, row.Fields) {
				t.Errorf("fields = %v, want %v", got, row.Fields)
			}
		})
	}
}

// The full section list is what the terminal's guided sections and the settings
// page read. The setup model stands beside it and must not shrink it.
func TestSetupModelLeavesTheSectionsAlone(t *testing.T) {
	t.Parallel()
	full := onboarding.BuildModel(onboarding.Options{Scope: onboarding.ScopeFull})
	if got := len(full.SectionStops()); got != len(onboarding.AllSectionKeys) {
		t.Errorf("sections = %d, want %d", got, len(onboarding.AllSectionKeys))
	}
	if !full.ImportsOnSave() {
		t.Error("the full section list no longer imports on save")
	}
	if len(onboarding.BuildSetupModel().SectionStops()) != 0 {
		t.Error("a setup step is mounted as a settings section")
	}
}
