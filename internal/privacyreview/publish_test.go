package privacyreview_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/privacyreview"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/publishes.yaml
var publishesYAML []byte

//go:embed testdata/publishes.manifest.yaml
var publishesManifestYAML []byte

type publishHow string

const (
	publishReviewed  publishHow = "reviewed"
	publishByHand    publishHow = "by_hand"
	publishAutomatic publishHow = "automatic"
)

type publishOutcome string

const (
	outcomeSent      publishOutcome = "sent"
	outcomeLookAgain publishOutcome = "look_again"
	// outcomeMissing holds a session in which a redaction is missing.
	outcomeMissing publishOutcome = "missing"
	outcomeHeld    publishOutcome = "held"
)

type publishCase struct {
	Name     string       `yaml:"name"`
	How      publishHow   `yaml:"how"`
	Messages []message    `yaml:"messages"`
	Before   []reviewStep `yaml:"before"`
	After    []reviewStep `yaml:"after"`
	Want     struct {
		Outcome publishOutcome `yaml:"outcome"`
		Sent    []string       `yaml:"sent"`
		NotSent []string       `yaml:"notSent"`
	} `yaml:"want"`
}

func TestPublish(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Cases []publishCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(publishesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(publishesManifestYAML, "publishes")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "publishes"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, tc.Messages)
			if _, err := w.service.Start(t.Context(), reviewedSession); err != nil {
				t.Fatal(err)
			}
			for _, step := range tc.Before {
				w.run(t, step)
			}
			var options []push.PipelineOption
			if tc.How == publishReviewed {
				// The page got its approval before what comes after. The digest it
				// stands for is what the publish has to give.
				review, err := w.db.SessionReview(t.Context(), reviewedSession)
				if err != nil {
					t.Fatal(err)
				}
				options = append(options, push.WithReviewedCopies(w.db, map[string]string{reviewedSession: review.OutputDigest}))
			}
			for _, step := range tc.After {
				w.run(t, step)
			}
			publisher, session := w.publish(t, tc.How, reviewedSession, options...)
			outcome := publishOutcome(session.Status.String())
			switch {
			case errors.Is(session.Error, push.ErrNotAsReviewed):
				outcome = outcomeLookAgain
			case session.Status == push.PushStatusHeld && session.HeldForPerson && strings.Contains(session.HeldReason, "possible password"):
				outcome = outcomeHeld
			case session.Status == push.PushStatusHeld && session.HeldForPerson && strings.Contains(session.HeldReason, "something you redacted"):
				outcome = outcomeMissing
			case session.Status == push.PushStatusNew:
				outcome = outcomeSent
			}
			if outcome != tc.Want.Outcome {
				t.Fatalf("the publish is %s (%v), want %s", outcome, session.Error, tc.Want.Outcome)
			}
			if sent := len(publisher.Calls) > 0; sent != (outcome == outcomeSent) {
				t.Fatalf("%d uploads for a publish that is %s", len(publisher.Calls), outcome)
			}
			if outcome != outcomeSent {
				return
			}
			request, err := json.Marshal(publisher.AuthoritativeCalls)
			if err != nil {
				t.Fatal(err)
			}
			whole := string(publisher.Calls[0].TranscriptBody) + string(request)
			for _, text := range tc.Want.Sent {
				if !strings.Contains(whole, testutil.FillImages(text)) {
					t.Errorf("%q was not sent", text)
				}
			}
			for _, text := range tc.Want.NotSent {
				if strings.Contains(whole, text) {
					t.Errorf("%q was sent", text)
				}
			}
		})
	}
}

func (w *world) publish(t *testing.T, how publishHow, id string, options ...push.PipelineOption) (*testutil.StubPublisher, push.SessionPushResult) {
	t.Helper()
	patterns, err := config.CustomPatternsToUserPatterns(w.config(t).Redaction.CustomPatterns)
	if err != nil {
		t.Fatal(err)
	}
	redactor, err := redact.NewRedactor(redact.Standard, patterns, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	publisher := &testutil.StubPublisher{StatusCode: 201, ReceiptTranscriptID: schema.TranscriptID(id), SchemaVersionResp: &schema.SchemaVersionResponse{
		MinPushContractVersion: "0.0.1", PushContractVersion: defaults.PublishSchemaVersion, ContentCapabilities: schema.AllContentCapabilities,
	}}
	run := push.PipelineConfig{FilterSessionIDs: []string{id}}
	if how == publishByHand {
		run.PublicationHold = privacyreview.HoldUndecided
	}
	cfg := &config.Config{Output: config.OutputConfig{BasePath: "/sync"}, Push: config.PushConfig{Method: config.PushMethodAll, Visibility: config.VisibilityPrivate, InstructionFiles: w.config(t).Push.InstructionFiles}}
	creds := &auth.Credentials{APIKey: "fake", KeyID: "kid-1", UserID: "uid-1", Username: "testuser", VillageURL: "https://village.example.com"}
	pipeline, err := push.NewPipeline(w.db, publisher, creds, cfg, &ingest.OSFileSystem{}, run, redactor, io.Discard, options...)
	if err != nil {
		t.Fatal(err)
	}
	result, err := pipeline.Run(context.WithoutCancel(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Sessions) != 1 {
		t.Fatalf("the run has %d sessions: %s", len(result.Sessions), result.EmptyReason)
	}
	return publisher, result.Sessions[0]
}
