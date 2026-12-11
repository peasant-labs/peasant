package main

import (
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/push"
)

// scanRefusalsFixturePath is the scan refusal fixture of the local API. Its
// size cases pin how the publish popup and the push plan name the same sizes,
// so the plan reads the cases the API test raises.
const scanRefusalsFixturePath = "../../internal/api/testdata/sync_redactions_refusals.yaml"

// planSizeCase is a size case of the scan refusal fixture, as the plan reads
// it. The fixture's other fields belong to the API and web tests.
type planSizeCase struct {
	Name     string `yaml:"name"`
	TooLarge *struct {
		DocumentBytes int `yaml:"documentBytes"`
		CapBytes      int `yaml:"capBytes"`
	} `yaml:"tooLarge"`
	Plan string `yaml:"plan"`
}

func loadPlanSizeCases(t *testing.T) []planSizeCase {
	t.Helper()
	data, err := os.ReadFile(scanRefusalsFixturePath)
	if err != nil {
		t.Fatalf("read %s: %v", scanRefusalsFixturePath, err)
	}
	var fixture struct {
		Cases []planSizeCase `yaml:"cases"`
	}
	if err := yaml.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("decode %s: %v", scanRefusalsFixturePath, err)
	}
	var sizes []planSizeCase
	for _, c := range fixture.Cases {
		if c.TooLarge != nil {
			sizes = append(sizes, c)
		}
	}
	if len(sizes) == 0 {
		t.Fatalf("%s has no size case for the plan to read", scanRefusalsFixturePath)
	}
	return sizes
}

// TestExplainOneNamesTheSizesOfASessionOverTheCap holds the push plan's detail
// for a session over the publication redaction cap to the sizes the publish
// popup names for it. Each size case is raised as push raises it, and the plan
// prints its sizes as the case pins them: a size just over the cap is rounded
// up, never printed as equal to the cap.
func TestExplainOneNamesTheSizesOfASessionOverTheCap(t *testing.T) {
	t.Parallel()
	const id = "0a0a0a0a-0000-4000-8000-00000000000b"
	for _, c := range loadPlanSizeCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			if c.Plan == "" {
				t.Fatalf("size case %s pins no plan sizes", c.Name)
			}
			refusal := push.TooLargeToPublish("transcript entries", c.TooLarge.DocumentBytes, c.TooLarge.CapBytes)
			results := map[string]push.SessionPushResult{id: {SessionID: id, Status: push.PushStatusError, Error: refusal}}
			entry := explainOne(id, planInputs{known: map[string]bool{id: true}}, nil, results, nil)
			if entry.Verdict != PlanNotReady || entry.Reason != ReasonTooLargeToPublish {
				t.Fatalf("verdict, reason = %s, %q; want %s, %q (detail %q)", entry.Verdict, entry.Reason, PlanNotReady, ReasonTooLargeToPublish, entry.Detail)
			}
			if !strings.Contains(entry.Detail, c.Plan) {
				t.Fatalf("detail = %q, want it to name the sizes %s", entry.Detail, c.Plan)
			}
		})
	}
}
