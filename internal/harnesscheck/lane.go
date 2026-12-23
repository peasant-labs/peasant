package harnesscheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// LaneOptions configures one stage-two lane run for one harness.
type LaneOptions struct {
	Harness      string
	UnderTest    VersionIdentity
	Control      VersionIdentity
	CorpusFS     fs.FS
	CanariesFS   fs.FS
	WorkRoot     string
	RunID        string
	ImageDigest  string
	CorpusOnly   bool
	CanaryRunner CanaryRunner
	Now          func() time.Time
}

// RunLane runs the corpus once (and, unless CorpusOnly, the canary pair) and
// returns the pure verdict projection. It opens no database, takes no run
// lock, and writes only under WorkRoot.
func RunLane(ctx context.Context, opts LaneOptions) (Verdict, error) {
	if !slices.Contains(allSupportedHarnesses(), opts.Harness) {
		return Verdict{}, fmt.Errorf("lane: harness %q is not supported by this check", opts.Harness)
	}
	if strings.TrimSpace(opts.WorkRoot) == "" {
		return Verdict{}, fmt.Errorf("lane: a caller-supplied output root is required")
	}
	if opts.CorpusFS == nil {
		opts.CorpusFS = DefaultFS
	}
	if opts.CanariesFS == nil {
		opts.CanariesFS = DefaultFS
	}
	if opts.CanaryRunner == nil {
		opts.CanaryRunner = ExecCanaryRunner{}
	}
	if strings.TrimSpace(opts.RunID) == "" {
		now := time.Now().UTC()
		if opts.Now != nil {
			now = opts.Now().UTC()
		}
		opts.RunID = newRunID(now)
	}
	workRoot, err := filepath.Abs(opts.WorkRoot)
	if err != nil {
		return Verdict{}, fmt.Errorf("lane: resolve output root: %w", err)
	}
	laneRoot := filepath.Join(workRoot, "lane-"+opts.Harness)
	if err := os.MkdirAll(laneRoot, 0o755); err != nil {
		return Verdict{}, fmt.Errorf("lane: create work root: %w", err)
	}

	digest, err := CorpusDigest(opts.CorpusFS, opts.Harness)
	if err != nil {
		return Verdict{}, fmt.Errorf("lane: corpus digest: %w", err)
	}
	fixtureIndex, err := LoadCorpus(opts.CorpusFS, opts.Harness)
	if err != nil {
		return Verdict{}, fmt.Errorf("lane: load corpus: %w", err)
	}
	materialized, err := MaterializeCorpus(opts.CorpusFS, opts.Harness, filepath.Join(laneRoot, "corpus"))
	if err != nil {
		return Verdict{}, fmt.Errorf("lane: materialize corpus: %w", err)
	}

	jobs := map[string]JobRecord{}
	var assertions []Assertion
	required := []JobName{JobCorpus}

	corpusCollector := NewKindCollector()
	outDir := filepath.Join(laneRoot, "corpus", "output")
	ingestFailures, err := runCorpusIngest(ctx, opts.Harness, materialized.SourceRoot, outDir, materialized.FixtureByFile, fixtureIndex, corpusCollector)
	if err != nil {
		return Verdict{}, fmt.Errorf("lane: corpus run: %w", err)
	}
	analysis, err := corpusCollector.Analyze(opts.Harness)
	if err != nil {
		return Verdict{}, err
	}
	jobs[string(JobCorpus)] = JobRecord{Status: JobStatusComplete}

	corpusIngest := Assertion{ID: AssertionCorpusIngest, Jobs: map[string]AssertionResult{string(JobCorpus): ResultPass}}
	if len(ingestFailures) > 0 {
		corpusIngest.Jobs[string(JobCorpus)] = ResultFail
		corpusIngest.Detail = &AssertionDetail{Fixture: ingestFailures[0].Fixture, Session: ingestFailures[0].Session, Error: ingestFailures[0].Error}
	}
	corpusNoUnknown := Assertion{ID: AssertionCorpusNoUnclassifiedKind, Jobs: map[string]AssertionResult{string(JobCorpus): ResultPass}}
	if len(analysis.Unclassified) > 0 {
		corpusNoUnknown.Jobs[string(JobCorpus)] = ResultFail
		corpusNoUnknown.Detail = &AssertionDetail{Kinds: analysis.Unclassified, Session: analysis.UnclassifiedSession}
	}
	corpusCoverage := Assertion{ID: AssertionCorpusCoverage, Jobs: map[string]AssertionResult{string(JobCorpus): ResultPass}}
	if len(analysis.Missing) > 0 {
		corpusCoverage.Jobs[string(JobCorpus)] = ResultFail
		corpusCoverage.Detail = &AssertionDetail{Keys: analysis.Missing}
	}
	assertions = append(assertions, corpusIngest, corpusNoUnknown, corpusCoverage)

	if !opts.CorpusOnly {
		declaration, scriptPath, err := LoadCanary(opts.CanariesFS, opts.Harness)
		if err != nil {
			return Verdict{}, fmt.Errorf("lane: %w", err)
		}
		scriptBytes, err := fs.ReadFile(opts.CanariesFS, scriptPath)
		if err != nil {
			return Verdict{}, fmt.Errorf("lane: read canary script: %w", err)
		}
		executedScript := filepath.Join(laneRoot, "scripts", opts.Harness, declaration.Script)
		if err := os.MkdirAll(filepath.Dir(executedScript), 0o755); err != nil {
			return Verdict{}, fmt.Errorf("lane: stage canary script: %w", err)
		}
		if err := os.WriteFile(executedScript, scriptBytes, 0o755); err != nil {
			return Verdict{}, fmt.Errorf("lane: stage canary script: %w", err)
		}
		required = append(required, JobControl, JobUnderTest)
		jobRuns := []struct {
			name    JobName
			version string
		}{
			{name: JobControl, version: opts.Control.Version},
			{name: JobUnderTest, version: opts.UnderTest.Version},
		}
		canaryIngest := Assertion{ID: AssertionCanaryIngest, Jobs: map[string]AssertionResult{}}
		canaryUnknown := Assertion{ID: AssertionCanaryNoUnclassifiedKind, Jobs: map[string]AssertionResult{}}
		for _, run := range jobRuns {
			jobDir := filepath.Join(laneRoot, "canary-"+string(run.name))
			if err := os.MkdirAll(jobDir, 0o755); err != nil {
				return Verdict{}, fmt.Errorf("lane: create canary job dir: %w", err)
			}
			request := CanaryJobRequest{Harness: opts.Harness, Version: run.version, Job: string(run.name), JobDir: jobDir, Declaration: declaration, Script: executedScript}
			runResult := opts.CanaryRunner.RunCanary(ctx, request)
			record, complete := EvaluateCanaryJob(request, runResult)
			jobs[string(run.name)] = record
			if !complete {
				canaryIngest.Jobs[string(run.name)] = ResultNotRun
				canaryUnknown.Jobs[string(run.name)] = ResultNotRun
				continue
			}
			sourceRoot := CanarySessionRoot(opts.Harness, jobDir)
			collector := NewKindCollector()
			outDir := filepath.Join(laneRoot, "canary-"+string(run.name)+"-output")
			failures, err := runCanaryIngest(ctx, opts.Harness, sourceRoot, outDir, collector)
			if err != nil {
				return Verdict{}, fmt.Errorf("lane: canary job %s corpus run: %w", run.name, err)
			}
			canaryAnalysis, err := collector.Analyze(opts.Harness)
			if err != nil {
				return Verdict{}, err
			}
			if len(failures) > 0 {
				canaryIngest.Jobs[string(run.name)] = ResultFail
				if canaryIngest.Detail == nil {
					canaryIngest.Detail = &AssertionDetail{Error: failures[0].Error, Session: failures[0].Session}
				}
			} else {
				canaryIngest.Jobs[string(run.name)] = ResultPass
			}
			if len(canaryAnalysis.Unclassified) > 0 {
				canaryUnknown.Jobs[string(run.name)] = ResultFail
				if canaryUnknown.Detail == nil {
					canaryUnknown.Detail = &AssertionDetail{Kinds: canaryAnalysis.Unclassified, Session: canaryAnalysis.UnclassifiedSession}
				} else {
					canaryUnknown.Detail.Kinds = append(canaryUnknown.Detail.Kinds, canaryAnalysis.Unclassified...)
				}
			} else {
				canaryUnknown.Jobs[string(run.name)] = ResultPass
			}
		}
		assertions = append(assertions, canaryIngest, canaryUnknown)
	}

	versions := ingest.HarvesterVersionRegistry[ingest.Harness(opts.Harness)]
	input := VerdictInput{
		RunID:     opts.RunID,
		Harness:   opts.Harness,
		UnderTest: opts.UnderTest,
		Control:   opts.Control,
		Corpus: CorpusIdentity{
			Digest:       digest,
			Fixtures:     len(fixtureIndex.Fixtures),
			ObservedKeys: len(analysis.Observed),
		},
		Adapter:    AdapterIdentity{AdapterVersion: versions.AdapterVersion, IndexerVersion: versions.IndexerVersion},
		Redaction:  RedactionIdentity{Version: redact.Version()},
		Image:      ImageIdentity{Digest: opts.ImageDigest},
		Jobs:       jobs,
		Assertions: assertions,
		Required:   required,
	}
	return BuildVerdict(input)
}

type ingestFailure struct {
	Fixture string
	Session string
	Error   string
}

// runCorpusIngest runs the store-free pipeline over the materialized corpus
// and collects classified keys through the production capture and generation
// paths. A store-free pipeline writes artifacts but has no store, so its
// indexer capture and generation exits do not run; this pass reads the
// pipeline's written transcript artifact with the registered production
// indexer to observe the same classification an ordinary store-backed harvest
// performs.
func runCorpusIngest(ctx context.Context, harness, sourceRoot, outputDir string, fixtureByPath map[string]string, index FixtureIndex, collector *KindCollector) ([]ingestFailure, error) {
	// Map every fixture's transcript content to its fixture id so a session
	// that errors names the fixture it came from.
	sessionFixture := make(map[string]string)
	for _, fixture := range index.Fixtures {
		for path, id := range fixtureByPath {
			if id != fixture.ID {
				continue
			}
			if strings.HasSuffix(path, "session_index.jsonl") {
				continue
			}
			sessionID, err := sessionIDFromFile(harness, path)
			if err == nil {
				sessionFixture[sessionID] = fixture.ID
			}
			if alias := rolloutUUIDFromFilename(path); alias != "" {
				sessionFixture[alias] = fixture.ID
			}
		}
	}
	return runIngestAndCensus(ctx, harness, sourceRoot, outputDir, fixtureByPath, sessionFixture, collector)
}

func runCanaryIngest(ctx context.Context, harness, sourceRoot, outputDir string, collector *KindCollector) ([]ingestFailure, error) {
	if _, err := os.Stat(sourceRoot); err != nil {
		return []ingestFailure{{Error: "canary job produced no session directory: " + err.Error()}}, nil
	}
	return runIngestAndCensus(ctx, harness, sourceRoot, outputDir, map[string]string{}, map[string]string{}, collector)
}

func runIngestAndCensus(ctx context.Context, harness, sourceRoot, outputDir string, fixtureByPath, sessionFixture map[string]string, collector *KindCollector) ([]ingestFailure, error) {
	fsys := &ingest.OSFileSystem{}
	sourceConfig := ingest.SourceConfig{Enabled: true, Paths: []ingest.ResolvedPath{ingest.ResolvedPath(sourceRoot)}}
	cfg := ingest.PipelineConfig{
		Sources:     map[ingest.Harness]ingest.SourceConfig{ingest.Harness(harness): sourceConfig},
		OutputDir:   ingest.ResolvedPath(outputDir),
		Parallelism: 1,
	}
	pipeline, err := ingest.NewPipeline(fsys, noGitResolver{}, ingest.DefaultAdapterRegistry, cfg)
	if err != nil {
		return nil, fmt.Errorf("construct store-free pipeline: %w", err)
	}
	result, err := pipeline.Run(ctx)
	if err != nil {
		return []ingestFailure{{Error: err.Error()}}, nil
	}
	failures := []ingestFailure{}
	outputBySession := make(map[string]string)
	for _, sessionResult := range result.Sessions {
		if sessionResult.Error != nil {
			id := sessionResult.SessionID.String()
			failures = append(failures, ingestFailure{Fixture: sessionFixture[id], Session: id, Error: sessionResult.Error.Error()})
			continue
		}
		outputBySession[sessionResult.SessionID.String()] = sessionResult.OutputPath
	}
	factory, ok := ingest.DefaultAdapterRegistry[ingest.Harness(harness)]
	if !ok {
		return nil, fmt.Errorf("harness %q has no registered adapter", harness)
	}
	adapter := factory(fsys, noGitResolver{}, salt.Salt{})
	discovered, err := adapter.Discover(ctx, sourceConfig)
	if err != nil {
		return append(failures, ingestFailure{Error: "discover: " + err.Error()}), nil
	}
	if len(discovered) == 0 {
		failures = append(failures, ingestFailure{Error: "no session was discovered under the corpus source root"})
	}
	indexer, ok := ingest.NewIndexerRegistry(fsys, ingest.IndexerRegistryOptions{})[ingest.Harness(harness)]
	if !ok {
		return nil, fmt.Errorf("harness %q has no registered indexer", harness)
	}
	seenFixtures := make(map[string]bool)
	for _, session := range discovered {
		collector.SetSession(session.SessionID.String())
		sourcePath := filepath.Clean(session.SourcePath.String())
		fixtureID := fixtureByPath[sourcePath]
		if fixtureID == "" {
			fixtureID = sessionFixture[session.SessionID.String()]
		}
		if fixtureID != "" {
			seenFixtures[fixtureID] = true
		}
		dataPath := sourcePath
		if outputPath := outputBySession[session.SessionID.String()]; outputPath != "" {
			transcriptPath := ingest.RetainedTranscriptPath(filepath.Join(outputPath, session.SessionID.String()+defaults.MetadataSuffix), session.SessionID, session.SourceFormat)
			if _, statErr := os.Stat(transcriptPath); statErr == nil {
				dataPath = transcriptPath
			}
		}
		data, readErr := os.ReadFile(dataPath)
		if readErr != nil {
			failures = append(failures, ingestFailure{Fixture: fixtureID, Session: session.SessionID.String(), Error: "read fixture transcript: " + readErr.Error()})
			continue
		}
		if err := classifyCensusSession(ctx, harness, indexer, session, data, outputBySession[session.SessionID.String()], collector); err != nil {
			failures = append(failures, ingestFailure{Fixture: fixtureID, Session: session.SessionID.String(), Error: err.Error()})
		}
	}
	reportedMissing := make(map[string]bool)
	for _, id := range fixtureByPath {
		if id == "" || seenFixtures[id] || reportedMissing[id] {
			continue
		}
		reportedMissing[id] = true
		failures = append(failures, ingestFailure{Fixture: id, Error: "fixture was not discovered by the production adapter"})
	}
	return failures, nil
}

func classifyCensusSession(ctx context.Context, harness string, indexer ingest.Indexer, session ingest.DiscoveredSession, data []byte, outputPath string, collector *KindCollector) error {
	retainedCtx := ingest.WithKindObserver(ctx, collector)
	capture, err := indexer.IndexTranscriptBytesForCapture(retainedCtx, session, data)
	if err != nil {
		var unrepresented *ingest.UnrepresentedRecordError
		if !errors.As(err, &unrepresented) {
			return fmt.Errorf("retained classification: %w", err)
		}
	} else {
		for _, unknown := range capture.RetainedUnknown {
			collector.AddRetainedUnknown(harness, unknown.Namespace, unknown.Kind)
		}
	}
	builder, ok := indexer.(ingest.GenerationBuilder)
	if !ok {
		return nil
	}
	var metadata *schema.UnifiedMetadata
	if outputPath != "" {
		metadataPath := filepath.Join(outputPath, session.SessionID.String()+defaults.MetadataSuffix)
		if raw, readErr := os.ReadFile(metadataPath); readErr == nil {
			decoded := schema.UnifiedMetadata{}
			if json.Unmarshal(raw, &decoded) == nil {
				metadata = &decoded
			}
		}
	}
	if metadata == nil {
		return fmt.Errorf("native classification: metadata artifact is missing for session %s", session.SessionID)
	}
	nativeCtx := ingest.WithKindObserver(ctx, collector)
	_, buildErr := builder.BuildGeneration(nativeCtx, ingest.GenerationBuildInput{
		Session:            session,
		GenerationID:       "harness-corpus-" + session.SessionID.String(),
		RecordedMetadata:   metadata,
		CapturedTranscript: data,
	})
	if buildErr != nil {
		var unrepresented *ingest.UnrepresentedRecordError
		if errors.As(buildErr, &unrepresented) {
			return nil
		}
		return fmt.Errorf("native classification: %w", buildErr)
	}
	return nil
}

// rolloutUUIDFromFilename reads the five-segment UUID suffix of a Codex
// rollout file name so a malformed rollout still attributes to its fixture.
func rolloutUUIDFromFilename(path string) string {
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if !strings.HasPrefix(base, "rollout-") {
		return ""
	}
	parts := strings.Split(base, "-")
	if len(parts) < 7 {
		return ""
	}
	candidate := strings.Join(parts[len(parts)-5:], "-")
	if _, err := ingest.NewSessionID(candidate); err != nil {
		return ""
	}
	return candidate
}

func sessionIDFromFile(harness, path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if identity := SessionIdentity(harness, data); identity != "" {
		return identity, nil
	}
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if base != "" {
		return base, nil
	}
	return "", fmt.Errorf("no session identity in %s", path)
}

// noGitResolver answers every Git question with nothing. The corpus run is
// store-free and offline: it never asks a host Git repository about a
// materialized fixture path.
type noGitResolver struct{}

func (noGitResolver) RemoteURL(context.Context, string) (string, error)      { return "", nil }
func (noGitResolver) Branch(context.Context, string) (string, error)         { return "", nil }
func (noGitResolver) Worktree(context.Context, string) (string, error)       { return "", nil }
func (noGitResolver) TrackingBranch(context.Context, string) (string, error) { return "", nil }
func (noGitResolver) UserEmail(context.Context) (string, error)              { return "", nil }
func (noGitResolver) WalkUpRemoteURL(context.Context, string) (string, string, error) {
	return "", "", nil
}
