package api

import (
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"syscall"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/ingest_finish.yaml
var ingestFinishData []byte

const ingestFinishPath = "internal/api/testdata/ingest_finish.yaml"

type ingestFinishCase struct {
	Name   string `yaml:"name"`
	New    int    `yaml:"new"`
	Failed int    `yaml:"failed"`
	Cause  string `yaml:"cause"`
	Ended  string `yaml:"ended"`
	Want   struct {
		State string `yaml:"state"`
		New   int    `yaml:"new"`
		Note  string `yaml:"note"`
		Error string `yaml:"error"`
	} `yaml:"want"`
}

func TestTheBrowserIsToldHowTheImportEnded(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string           `yaml:"requiredNames"`
		Cases         []ingestFinishCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(ingestFinishData, &fixture); err != nil {
		t.Fatal(err)
	}
	causes := map[string]error{
		"disk":       fmt.Errorf("pipeline start: %w", &fs.PathError{Op: "mkdir", Path: "/data/peasant/peasant-sync", Err: syscall.ENOSPC}),
		"unreadable": errors.New("the source can't be read"),
	}
	present := map[string]bool{}
	for _, test := range fixture.Cases {
		present[test.Name] = true
		handler := &syncHandler{}
		if test.Ended != "" {
			handler.setIngestError(causes[test.Ended])
		} else {
			result := &ingest.PipelineResult{Summary: ingest.PipelineSummary{New: test.New, Errors: test.Failed}}
			for range test.Failed {
				result.Sessions = append(result.Sessions, ingest.SessionResult{Status: ingest.DiffNew, NotStored: causes[test.Cause]})
			}
			handler.finishIngest(result, &builtIngest{})
		}
		want := schema.LocalKickstartIngest{State: schema.LocalKickstartIngestState(test.Want.State), New: test.Want.New, Note: test.Want.Note, Error: test.Want.Error}
		if got := handler.ingestWire(); got != want {
			t.Errorf("%s: the browser is told %+v, want %+v", test.Name, got, want)
		}
	}
	if err := testutil.RequireFixtureNames(ingestFinishPath, "case", fixture.RequiredNames, present); err != nil {
		t.Fatal(err)
	}
}
