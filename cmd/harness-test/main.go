// Command harness-test runs the harness drift check: it lists resolved releases
// against the committed registry, runs the store-free corpus lane and canary
// pair in a container, adds redacted corpus fixtures, watches upstream releases
// and reports verdicts. It is a separate binary from peasant so the product
// binary carries no test-only path.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/harnesscheck"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/redact"
)

// Exit statuses distinguish the four run names; 1 is a usage or runtime error.
const (
	exitPassed         = 0
	exitError          = 1
	exitDrift          = 2
	exitDefect         = 3
	exitInfrastructure = 4
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return exitError
	}
	switch args[0] {
	case "check":
		return runCheck(ctx, args[1:], stdout, stderr)
	case "corpus":
		return runCorpus(ctx, args[1:], stdout, stderr)
	case "releases":
		return runReleases(ctx, args[1:], stdout, stderr)
	case "watch":
		return runWatch(ctx, args[1:], stdout, stderr)
	case "lane-run":
		return runLane(ctx, args[1:], stdout, stderr)
	case "report":
		return runReport(ctx, args[1:], stdout, stderr)
	case "-h", "--help", subcommandHelp:
		usage(stdout)
		return exitPassed
	default:
		fmt.Fprintf(stderr, "harness-test: unknown command %q\n", args[0])
		usage(stderr)
		return exitError
	}
}

const (
	subcommandHelp = "help"
	subcommandAdd  = "add"
)

func usage(w io.Writer) {
	fmt.Fprint(w, `usage:
  harness-test check --harness <id> (--control | --version <v>) [--canary | --corpus-only]
  harness-test corpus add --harness <id> --session <path> --capture-version <v> --substitute <name>... [--source history] [--reviewed-by <handle>]
  harness-test releases [--json]
  harness-test watch [--force-all] [--json]
  harness-test lane-run --harness <id> --version <v> --work-root <dir> --image-digest <d> [--control-version <v>] [--corpus-only] [--run-id <id>] [--corpus-fs <dir>]
                           (--control-version is required unless --corpus-only)
  harness-test report --verdict <path>... --run-url <url> [--repo <owner/name>] [--registry-path <path>] [--upstream <harness=text>]...
`)
}

func corpusFS(path string) (fs.FS, error) {
	if strings.TrimSpace(path) == "" {
		return harnesscheck.DefaultFS, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("corpus fs %s: %w", path, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("corpus fs %s is not a directory", path)
	}
	return os.DirFS(path), nil
}

func exitForOutcome(outcome harnesscheck.RunName) int {
	switch outcome {
	case harnesscheck.RunPassed:
		return exitPassed
	case harnesscheck.RunDrift:
		return exitDrift
	case harnesscheck.RunDefect:
		return exitDefect
	case harnesscheck.RunInfrastructure:
		return exitInfrastructure
	default:
		return exitError
	}
}

func summaryText(v harnesscheck.Verdict) string {
	var b strings.Builder
	fmt.Fprintf(&b, "harness %s: %s\n", v.Harness, v.Outcome)
	fmt.Fprintf(&b, "  under test %s (control %s)\n", v.UnderTest.Version, v.Control.Version)
	fmt.Fprintf(&b, "  corpus digest %s, %d fixtures, %d observed keys\n", v.Corpus.Digest, v.Corpus.Fixtures, v.Corpus.ObservedKeys)
	for _, name := range []string{string(harnesscheck.JobCorpus), string(harnesscheck.JobControl), string(harnesscheck.JobUnderTest)} {
		if record, ok := v.Jobs[name]; ok {
			fmt.Fprintf(&b, "  job %s: %s", name, record.Status)
			if record.Reason != "" {
				fmt.Fprintf(&b, " (%s)", record.Reason)
			}
			fmt.Fprintf(&b, "\n")
		}
	}
	for _, assertion := range v.Assertions {
		parts := make([]string, 0, len(assertion.Jobs))
		keys := make([]string, 0, len(assertion.Jobs))
		for job := range assertion.Jobs {
			keys = append(keys, job)
		}
		sort.Strings(keys)
		for _, job := range keys {
			parts = append(parts, job+"="+string(assertion.Jobs[job]))
		}
		fmt.Fprintf(&b, "  %s: %s\n", assertion.ID, strings.Join(parts, " "))
		if assertion.Detail != nil {
			if len(assertion.Detail.Keys) > 0 {
				fmt.Fprintf(&b, "    missing: %s\n", strings.Join(assertion.Detail.Keys, ", "))
			}
			if len(assertion.Detail.Kinds) > 0 {
				names := make([]string, 0, len(assertion.Detail.Kinds))
				for _, kind := range assertion.Detail.Kinds {
					names = append(names, kind.Context+"/"+kind.Namespace+"/"+kind.Kind)
				}
				fmt.Fprintf(&b, "    unclassified: %s\n", strings.Join(names, ", "))
			}
			if assertion.Detail.Fixture != "" {
				fmt.Fprintf(&b, "    fixture: %s\n", assertion.Detail.Fixture)
			}
			if assertion.Detail.Error != "" {
				fmt.Fprintf(&b, "    error: %s\n", assertion.Detail.Error)
			}
		}
	}
	if len(v.Issues) > 0 {
		classes := make([]string, 0, len(v.Issues))
		for _, issue := range v.Issues {
			classes = append(classes, string(issue.Class)+" ("+string(issue.PrimaryAssertion)+")")
		}
		fmt.Fprintf(&b, "  issues: %s\n", strings.Join(classes, ", "))
	}
	if v.Reason != "" {
		fmt.Fprintf(&b, "  reason: %s\n", v.Reason)
	}
	return b.String()
}

func runLane(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("lane-run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	harness := flags.String("harness", "", "harness id")
	version := flags.String("version", "", "release under test")
	controlVersion := flags.String("control-version", "", "pinned control release")
	workRoot := flags.String("work-root", "", "caller-supplied disposable output root")
	corpusPath := flags.String("corpus-fs", "", "mounted read-only corpus root")
	imageDigest := flags.String("image-digest", "", "image digest the lane ran in")
	runID := flags.String("run-id", "", "run identifier")
	corpusOnly := flags.Bool("corpus-only", false, "run only the corpus job")
	if err := flags.Parse(args); err != nil {
		return exitError
	}
	if *harness == "" || *version == "" || *workRoot == "" || *imageDigest == "" {
		fmt.Fprintln(stderr, "harness-test lane-run: --harness, --version, --work-root and --image-digest are required")
		return exitError
	}
	if !*corpusOnly && *controlVersion == "" {
		fmt.Fprintln(stderr, "harness-test lane-run: --control-version is required for a full run")
		return exitError
	}
	corpus, err := corpusFS(*corpusPath)
	if err != nil {
		fmt.Fprintln(stderr, "harness-test:", err)
		return exitError
	}
	options := harnesscheck.LaneOptions{
		Harness:     *harness,
		UnderTest:   harnesscheck.VersionIdentity{Version: *version},
		Control:     harnesscheck.VersionIdentity{Version: *controlVersion},
		CorpusFS:    corpus,
		CanariesFS:  corpus,
		WorkRoot:    *workRoot,
		RunID:       *runID,
		ImageDigest: *imageDigest,
		CorpusOnly:  *corpusOnly,
	}
	verdict, err := harnesscheck.RunLane(ctx, options)
	if err != nil {
		fmt.Fprintln(stderr, "harness-test:", err)
		return exitError
	}
	encoded, err := json.MarshalIndent(verdict, "", "  ")
	if err != nil {
		fmt.Fprintln(stderr, "harness-test:", err)
		return exitError
	}
	fmt.Fprintln(stdout, string(encoded))
	fmt.Fprint(stderr, summaryText(verdict))
	return exitForOutcome(verdict.Outcome)
}

func runCheck(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	flags.SetOutput(stderr)
	harness := flags.String("harness", "", "harness id")
	control := flags.Bool("control", false, "test the registry's validated_through release")
	version := flags.String("version", "", "release under test")
	corpusOnly := flags.Bool("corpus-only", false, "run only the offline corpus half")
	canary := flags.Bool("canary", false, "run the canary pair (the default for a full check)")
	corpusPath := flags.String("corpus-fs", "", "corpus package directory (default embedded)")
	podman := flags.String("podman", "podman", "podman executable")
	if err := flags.Parse(args); err != nil {
		return exitError
	}
	if *canary && *corpusOnly {
		fmt.Fprintln(stderr, "harness-test check: --canary and --corpus-only are mutually exclusive")
		return exitError
	}
	both := *control && *version != ""
	neither := !*control && *version == ""
	if both || neither {
		fmt.Fprintln(stderr, "harness-test check: name exactly one of --control or --version")
		return exitError
	}
	corpus, err := corpusFS(*corpusPath)
	if err != nil {
		fmt.Fprintln(stderr, "harness-test:", err)
		return exitError
	}
	registry, err := harnesscheck.LoadRegistry(corpus)
	if err != nil {
		fmt.Fprintln(stderr, "harness-test:", err)
		return exitError
	}
	record, ok := registry.Record(*harness)
	if !ok {
		fmt.Fprintf(stderr, "harness-test check: harness %q has no registry record\n", *harness)
		return exitError
	}
	pinned := record.ValidatedThrough
	underTest := *version
	if *control {
		underTest = pinned
	}
	repoRoot, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(stderr, "harness-test:", err)
		return exitError
	}
	packageDir := *corpusPath
	if packageDir == "" {
		packageDir = filepath.Join(repoRoot, "internal", "harnesscheck")
	}
	workRoot, err := os.MkdirTemp("", "harness-check-")
	if err != nil {
		fmt.Fprintln(stderr, "harness-test:", err)
		return exitError
	}
	defer os.RemoveAll(workRoot)
	imageTag := "peasant-harness-test:local"
	build := exec.CommandContext(ctx, *podman, "build", "-t", imageTag, "-f", filepath.Join("cmd", "harness-test", "Containerfile"), ".")
	build.Dir = repoRoot
	if output, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(stderr, "harness-test: build image: %v\n%s", err, output)
		return exitError
	}
	digestOutput, err := exec.CommandContext(ctx, *podman, "image", "inspect", "--format", "{{.Digest}}", imageTag).Output()
	if err != nil {
		fmt.Fprintf(stderr, "harness-test: read image digest: %v\n", err)
		return exitError
	}
	imageDigest := strings.TrimSpace(string(digestOutput))
	runArgs := []string{"run", "--rm", "-v", packageDir + ":/harness:ro", "-v", workRoot + ":/out"}
	if *corpusOnly {
		runArgs = append(runArgs, "--network=none")
	} else {
		for _, name := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY"} {
			if value := os.Getenv(name); value != "" {
				runArgs = append(runArgs, "-e", name)
			}
		}
	}
	runID := fmt.Sprintf("local-%d", time.Now().UTC().UnixNano())
	runArgs = append(runArgs, imageTag, "lane-run",
		"--harness", *harness,
		"--control-version", pinned,
		"--version", underTest,
		"--corpus-fs", "/harness",
		"--work-root", "/out",
		"--image-digest", imageDigest,
		"--run-id", runID,
	)
	if *corpusOnly {
		runArgs = append(runArgs, "--corpus-only")
	}
	command := exec.CommandContext(ctx, *podman, runArgs...)
	command.Stdout = stdout
	command.Stderr = stderr
	if err := command.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		fmt.Fprintln(stderr, "harness-test:", err)
		return exitError
	}
	return exitPassed
}

func runCorpus(_ context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != subcommandAdd {
		fmt.Fprintln(stderr, "harness-test corpus: expected subcommand add")
		return exitError
	}
	flags := flag.NewFlagSet("corpus add", flag.ContinueOnError)
	flags.SetOutput(stderr)
	harness := flags.String("harness", "", "harness id")
	session := flags.String("session", "", "path to one recorded session")
	captureVersion := flags.String("capture-version", "", "release that wrote the bytes")
	substitutes := stringSliceFlag{}
	flags.Var(&substitutes, "substitute", "personal name to substitute; repeatable")
	source := flags.String("source", string(harnesscheck.FixtureSourceHistory), "fixture source: history or canary")
	reviewedBy := flags.String("reviewed-by", "", "reviewer handle for a history privacy pass")
	reviewedAt := flags.String("reviewed-at", "", "review date YYYY-MM-DD")
	corpusDir := flags.String("corpus-dir", filepath.Join("internal", "harnesscheck", "corpus"), "corpus directory")
	if err := flags.Parse(args[1:]); err != nil {
		return exitError
	}
	options := harnesscheck.AddOptions{
		CorpusDir:      *corpusDir,
		Harness:        *harness,
		SessionPath:    *session,
		CaptureVersion: *captureVersion,
		Substitute:     substitutes,
		Source:         harnesscheck.FixtureSource(*source),
		ReviewedBy:     *reviewedBy,
		RedactionVer:   redact.Version(),
	}
	if *reviewedAt != "" {
		parsed, err := time.Parse("2006-01-02", *reviewedAt)
		if err != nil {
			fmt.Fprintln(stderr, "harness-test:", err)
			return exitError
		}
		options.ReviewedAt = parsed
	}
	result, err := harnesscheck.AddFixture(options)
	if err != nil {
		fmt.Fprintln(stderr, "harness-test:", err)
		return exitError
	}
	encoded, _ := json.MarshalIndent(result, "", "  ")
	fmt.Fprintln(stdout, string(encoded))
	return exitPassed
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(value string) error {
	*s = append(*s, value)
	return nil
}

// ReleaseComparison is one row of the display-only releases report.
type ReleaseComparison struct {
	Harness                string `json:"harness"`
	ValidatedThrough       string `json:"validated_through"`
	ResolvedVersion        string `json:"resolved_version,omitempty"`
	ResolvedFrom           string `json:"resolved_from,omitempty"`
	UpstreamSignal         string `json:"upstream_signal"`
	UpToDate               bool   `json:"up_to_date"`
	Error                  string `json:"error,omitempty"`
	RecordedAdapterVersion int    `json:"recorded_adapter_version"`
	RecordedIndexerVersion int    `json:"recorded_indexer_version"`
	CurrentAdapterVersion  int    `json:"current_adapter_version"`
	CurrentIndexerVersion  int    `json:"current_indexer_version"`
	AdapterVerdictStale    bool   `json:"adapter_verdict_stale"`
	RecordedRedaction      string `json:"recorded_redaction_version"`
	CurrentRedaction       string `json:"current_redaction_version"`
	RedactionVerdictStale  bool   `json:"redaction_verdict_stale"`
}

func runReleases(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("releases", flag.ContinueOnError)
	flags.SetOutput(stderr)
	asJSON := flags.Bool(defaults.JSONFlagName, false, "print JSON")
	corpusPath := flags.String("corpus-fs", "", "corpus package directory (default embedded)")
	if err := flags.Parse(args); err != nil {
		return exitError
	}
	corpus, err := corpusFS(*corpusPath)
	if err != nil {
		fmt.Fprintln(stderr, "harness-test:", err)
		return exitError
	}
	registry, err := harnesscheck.LoadRegistry(corpus)
	if err != nil {
		fmt.Fprintln(stderr, "harness-test:", err)
		return exitError
	}
	resolver := harnesscheck.NewHTTPResolver()
	rows := []ReleaseComparison{}
	for _, harness := range registry.SupportedHarnesses() {
		record := registry.Harnesses[harness]
		versions := ingest.HarvesterVersionRegistry[ingest.Harness(harness)]
		row := ReleaseComparison{
			Harness:                harness,
			ValidatedThrough:       record.ValidatedThrough,
			UpstreamSignal:         string(record.ReleaseSource.UpstreamSignal),
			RecordedAdapterVersion: record.Evidence.AdapterVersion,
			RecordedIndexerVersion: record.Evidence.IndexerVersion,
			CurrentAdapterVersion:  versions.AdapterVersion,
			CurrentIndexerVersion:  versions.IndexerVersion,
			RecordedRedaction:      record.Evidence.RedactionVersion,
			CurrentRedaction:       redact.Version(),
		}
		row.AdapterVerdictStale = record.Evidence.AdapterVersion < versions.AdapterVersion || record.Evidence.IndexerVersion < versions.IndexerVersion
		row.RedactionVerdictStale = record.Evidence.RedactionVersion != redact.Version()
		resolved, resolveErr := resolver.Resolve(ctx, record.ReleaseSource)
		if resolveErr != nil {
			row.Error = resolveErr.Error()
		} else {
			row.ResolvedVersion = resolved.Version
			row.ResolvedFrom = resolved.ResolvedFrom
			row.UpToDate = resolved.Version == record.ValidatedThrough
		}
		rows = append(rows, row)
	}
	if *asJSON {
		encoded, _ := json.MarshalIndent(rows, "", "  ")
		fmt.Fprintln(stdout, string(encoded))
		return exitPassed
	}
	for _, row := range rows {
		status := "up to date"
		if row.Error != "" {
			status = "unresolved: " + row.Error
		} else if !row.UpToDate {
			status = "changed " + row.ValidatedThrough + " -> " + row.ResolvedVersion
		}
		fmt.Fprintf(stdout, "%s: %s (%s)\n", row.Harness, status, row.UpstreamSignal)
		if row.AdapterVerdictStale {
			fmt.Fprintf(stdout, "  recorded verdict ran under adapter %d/indexer %d; this build declares adapter %d/indexer %d (display only)\n",
				row.RecordedAdapterVersion, row.RecordedIndexerVersion, row.CurrentAdapterVersion, row.CurrentIndexerVersion)
		}
		if row.RedactionVerdictStale {
			fmt.Fprintf(stdout, "  recorded verdict ran under redaction %s; this build declares %s (display only)\n", row.RecordedRedaction, row.CurrentRedaction)
		}
	}
	return exitPassed
}

func runWatch(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("watch", flag.ContinueOnError)
	flags.SetOutput(stderr)
	forceAll := flags.Bool("force-all", false, "run every supported harness regardless of version")
	_ = flags.Bool(defaults.JSONFlagName, false, "print JSON (the only watch output format)")
	corpusPath := flags.String("corpus-fs", "", "corpus package directory (default embedded)")
	if err := flags.Parse(args); err != nil {
		return exitError
	}
	corpus, err := corpusFS(*corpusPath)
	if err != nil {
		fmt.Fprintln(stderr, "harness-test:", err)
		return exitError
	}
	registry, err := harnesscheck.LoadRegistry(corpus)
	if err != nil {
		fmt.Fprintln(stderr, "harness-test:", err)
		return exitError
	}
	result := harnesscheck.Watch(ctx, registry, harnesscheck.NewHTTPResolver(), time.Now().UTC(), *forceAll)
	encoded, _ := json.MarshalIndent(result, "", "  ")
	fmt.Fprintln(stdout, string(encoded))
	return exitPassed
}

func runReport(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("report", flag.ContinueOnError)
	flags.SetOutput(stderr)
	verdicts := stringSliceFlag{}
	flags.Var(&verdicts, "verdict", "path to a verdict JSON file; repeatable")
	repo := flags.String("repo", os.Getenv("GITHUB_REPOSITORY"), "GitHub repository owner/name")
	registryPath := flags.String("registry-path", "internal/harnesscheck/registry.yaml", "registry path in the repository")
	runURL := flags.String("run-url", "", "run URL recorded in evidence and comments")
	upstream := stringSliceFlag{}
	flags.Var(&upstream, "upstream", "harness=upstream summary; repeatable")
	token := flags.String("token", "", "GitHub token (defaults to GITHUB_TOKEN)")
	if err := flags.Parse(args); err != nil {
		return exitError
	}
	if len(verdicts) == 0 {
		fmt.Fprintln(stderr, "harness-test report: at least one --verdict is required")
		return exitError
	}
	if strings.TrimSpace(*repo) == "" {
		fmt.Fprintln(stderr, "harness-test report: --repo or GITHUB_REPOSITORY is required")
		return exitError
	}
	if strings.TrimSpace(*runURL) == "" {
		fmt.Fprintln(stderr, "harness-test report: --run-url is required")
		return exitError
	}
	upstreamMap := map[string]string{}
	for _, entry := range upstream {
		parts := strings.SplitN(entry, "=", 2)
		if len(parts) == 2 {
			upstreamMap[parts[0]] = parts[1]
		}
	}
	tokenValue := *token
	if tokenValue == "" {
		tokenValue = os.Getenv("GITHUB_TOKEN")
	}
	client := harnesscheck.NewGitHubClient(*repo, tokenValue)
	outcomes := []harnesscheck.ReportOutcome{}
	var failures []string
	for _, path := range verdicts {
		raw, err := os.ReadFile(path)
		if err != nil {
			failures = append(failures, fmt.Sprintf("read %s: %v", path, err))
			continue
		}
		verdict, err := harnesscheck.ParseVerdict(raw)
		if err != nil {
			failures = append(failures, fmt.Sprintf("decode %s: %v", path, err))
			continue
		}
		outcome, err := harnesscheck.ReportVerdict(ctx, verdict, client, harnesscheck.ReportOptions{
			RegistryPath:   *registryPath,
			RunURL:         *runURL,
			UpstreamByHarn: upstreamMap,
		})
		if err != nil {
			failures = append(failures, fmt.Sprintf("report %s: %v", path, err))
			continue
		}
		outcomes = append(outcomes, outcome)
	}
	for _, failure := range failures {
		fmt.Fprintln(stderr, "harness-test report:", failure)
	}
	encoded, _ := json.MarshalIndent(outcomes, "", "  ")
	fmt.Fprintln(stdout, string(encoded))
	if len(failures) > 0 {
		return exitError
	}
	return exitPassed
}
