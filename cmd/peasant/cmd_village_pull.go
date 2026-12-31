package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/collectiveobservations"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/perf"
	"github.com/peasant-labs/peasant/internal/pull"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/schema"
	"github.com/spf13/cobra"
)

// requireVillageCredentials loads and validates credentials for a
// village-CONTACTING command (pull, remote list, annotations sync). The gate
// MIRRORS cmd_push.go:77-86 EXACTLY: it fails fast logged-out with an actionable
// error naming `peasant village login`, and separately rejects a missing village
// URL. Purely-local commands (`list --local`, `context`) MUST NOT call this.
func requireVillageCredentials(cmd *cobra.Command) (*auth.Credentials, error) {
	creds, err := auth.LoadCredentialsFrom(configDirOverride(cmd))
	if err != nil {
		return nil, fmt.Errorf("load credentials: %w", err)
	}
	if creds == nil || !creds.IsValid() {
		return nil, fmt.Errorf("not logged in — run 'peasant village login' first")
	}
	if creds.VillageURL == "" {
		return nil, fmt.Errorf("peasant online URL is not set — run 'peasant village login' to re-link your account")
	}
	return creds, nil
}

// newVillageClientFromCreds constructs the production *village.VillageClient from
// loaded credentials. Centralizing the one-line construction means a future
// client-signature change touches a single site (used by villagePullPipeline and
// runVillageTranscriptsListRemote).
func newVillageClientFromCreds(creds *auth.Credentials) *village.VillageClient {
	return village.NewVillageClient(creds.VillageURL, creds.APIKey, nil)
}

// villagePullPipeline constructs a pull.Pipeline wired with real dependencies:
// a *village.VillageClient (the VillageReader, NegotiatePull called once per
// command inside the pipeline op), the opened *store.Store (PullStore), the
// system clock, the requester credentials mapped to pull.Credentials, and the
// resolved village-pulls root honoring --data-dir. The caller owns db's lifetime.
func villagePullPipeline(cmd *cobra.Command, creds *auth.Credentials, db *store.Store, options ...pull.PipelineOption) *pull.Pipeline {
	return villagePullPipelineWith(cmd, creds, db, newVillageClientFromCreds(creds), options...)
}

// newBulkPullVillageClient builds the one client a bulk pull shares between its
// listing driver and its pipeline. Its connection pool is sized to the resolved
// --concurrency (never below the default pool), so every worker's content read
// has a connection to use instead of queueing behind a fixed pool.
func newBulkPullVillageClient(creds *auth.Credentials, concurrency int) *village.VillageClient {
	return village.NewVillageClient(creds.VillageURL, creds.APIKey,
		village.NewPooledHTTPClient(creds.VillageURL, max(village.DefaultPoolSize, concurrency)))
}

// villagePullPipelineWith is villagePullPipeline over a caller-built client, so
// a bulk pull's driver and pipeline share one connection pool.
func villagePullPipelineWith(cmd *cobra.Command, creds *auth.Credentials, db *store.Store, client *village.VillageClient, options ...pull.PipelineOption) *pull.Pipeline {
	pullsRoot := string(defaults.ResolveVillagePullsDirPathWith(dataDirOverride(cmd)))
	return pull.NewPipeline(
		client,
		pull.NewFileSystem(pullsRoot),
		db,
		pull.SystemClock{},
		pull.Credentials{UserID: creds.UserID, VillageURL: creds.VillageURL},
		pullsRoot,
		options...,
	)
}

type pullActionAssociations struct {
	service  *collectiveobservations.Service
	original auth.CredentialSnapshot
}

var _ pull.AssociationObserver = (*pullActionAssociations)(nil)

func (a *pullActionAssociations) ObserveAssociations(ctx context.Context, id schema.TranscriptID) (schema.PullAssociationMetadataResult, error) {
	return a.service.ObserveAssociationsFor(ctx, a.original, id)
}

// buildVillageTranscriptsPullCommand constructs `village transcripts pull
// <uuid|url>` (L2). Login is REQUIRED (it contacts the village). It resolves the
// ref, negotiates the pull contract once (inside the pipeline), fetches the
// transcript blob + annotations, and lands them atomically. Output conventions
// MIRROR push: the human summary goes to stdout, notices/dry-run banners to
// stderr, and --json emits a parseable result. Exit code keys off the typed
// PullStatus (0 for pulled/up-to-date; non-zero otherwise) — never a string.
func buildVillageTranscriptsPullCommand() *cobra.Command {
	var (
		force          bool
		dryRun         bool
		jsonOutput     bool
		verbose        bool
		quiet          bool
		collectiveRefs []string
		user           string
		concurrency    int
		timing         bool
		profileOutput  string
		profileTrace   string
	)

	cmd := &cobra.Command{
		Use:   "pull [<uuid|url>] [--collective <ref>]...",
		Short: "Pull one transcript, or a collective's transcripts, from peasant online (login required)",
		Long: fmt.Sprintf(`Pull one transcript (and the annotations authored on it), or every transcript an
accessible collective holds, from peasant online into the local
village-pulls/ namespace and the pulled-transcripts index. Pulled data is foreign
and one-way: it never enters ingest, analytics, or your annotate-push candidate
set.

Choose exactly one selection. A transcript reference is its UUID or a pasted
peasant online web URL. --collective names a server-visible collective by its exact
name, UUID, or selected peasant online's /collectives/<uuid> or legacy /groups/<uuid>
page URL. Full installation base paths must match. It is repeatable, and several
values pull the union, each transcript once. A collective holds the transcripts
offered to it and approved, so a transcript the caller owns but never shared with
a listed collective is not part of the selection. --user keeps only the
transcripts one peasant online account contributed: combine it with --collective for a
single collective, or pass it alone to span every collective the caller can pull
from.

A bulk pull reads its transcripts with bounded parallelism: --concurrency (1 to
%d, default %d) bounds how many content reads are in flight at once, and 1 reads
serially in listed order. Above 1, per-transcript human lines print as each read
finishes while the closing summary and --json keep listed order. The connection
pool grows with --concurrency, so the reads it allows never queue behind the
pool. The schedule never changes the outcome — the same transcripts land, with
the same counts and exit code — it only overlaps the reads. A failure in one
transcript never stops the others.

An explicit live collective selection is recorded as a local tracking preference
after all references resolve and its required listing succeeds, even when empty.
It does not join, publish, or grant access. Bare --user keeps existing membership
discovery. Dry runs do not add tracking or new metadata auth/detail requests.

--dry-run reports what WOULD be pulled (and why / why-not) without writing
anything. After successful content, optional viewer-disclosed collective metadata
is refreshed separately, including when the content is already current. A
metadata failure warns on stderr without changing successful content's exit code;
--json retains the content envelope and adds associationMetadata with its true
observation state and date. Content authorization and negotiation still must
succeed. Dry runs do not refresh metadata.`, pull.MaxPullConcurrency, pull.DefaultPullConcurrency),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// Past argument validation, every failure here is a RUNTIME error
			// (auth gate, unreachable village, pipeline) — not a usage error. Cobra
			// dumps the Usage/Flags block on any RunE error unless silenced, which
			// drowns the actionable one-liner (e.g. "not logged in — run 'peasant
			// village login' first"). Silence usage so runtime errors stand alone;
			// cobra still prints usage for genuine arg/flag misuse (handled before RunE).
			cmd.SilenceUsage = true

			level, levelErr := resolveOutputLevel(quiet, verbose)
			if levelErr != nil {
				return levelErr
			}

			// Validate --concurrency at the boundary, before credentials or
			// the database are touched: an explicit value outside the
			// allowed range is refused with the range named, never clamped
			// or silently ignored. It bounds only the bulk (collective)
			// schedule; a single-transcript pull reads one transcript
			// either way.
			resolvedConcurrency, err := pull.ResolvePullConcurrency(cmd.Flags().Changed("concurrency"), concurrency)
			if err != nil {
				return err
			}

			// Exactly one selection: a transcript reference, or the collective/collaborator
			// filters. Checked before any credential or database work so a misuse cannot
			// half-run.
			filters := len(collectiveRefs) > 0 || user != ""
			if len(args) > 0 && filters {
				return fmt.Errorf("choose one selection: a transcript reference, or --collective/--user, not both")
			}
			if len(args) == 0 && !filters {
				return fmt.Errorf("nothing to pull: pass a transcript UUID or a peasant online web URL, or one or more --collective values, or --user")
			}

			var ref pull.TranscriptRef
			if len(args) == 1 {
				parsed, err := pull.ParseTranscriptRef(args[0])
				if err != nil {
					return err
				}
				ref = parsed
			}

			// Profile output paths are validated before any pull work, mirroring
			// push: a profile that cannot be written must refuse the run rather
			// than pull and then report the evidence is missing.
			if err := validateProfilePaths("village pull",
				"at startup, before credentials were loaded and before any transcript was read or pulled",
				"nothing was pulled",
				// Pre-capitalized by the caller: the validators must not
				// capitalize by first byte, which mangles non-ASCII runes.
				"Nothing was pulled and no profile file was written.",
				profileOutput, profileTrace,
				cmd.Flags().Changed("profile-output"), cmd.Flags().Changed("profile-trace")); err != nil {
				return err
			}
			var traceFile *profileTraceFile
			if profileTrace != "" {
				var err error
				traceFile, err = openProfileTraceFile("village pull", "nothing was pulled", profileTrace)
				if err != nil {
					return err
				}
				defer traceFile.discard()
			}

			creds, err := requireVillageCredentials(cmd)
			if err != nil {
				return err
			}
			var original auth.CredentialSnapshot
			if !dryRun {
				original, err = auth.CaptureCredentials(cmd.Context(), configDirOverride(cmd))
				if err != nil {
					return err
				}
				captured := original.Credentials()
				creds = &captured
			}

			db, cleanup, err := openDB(cmd)
			if err != nil {
				return err
			}
			defer cleanup()
			options := []pull.PipelineOption{}
			var observations *collectiveobservations.Service
			if !dryRun {
				observations = collectiveobservations.New(collectiveobservations.Dependencies{Store: db, ConfigHome: configDirOverride(cmd)})
				options = append(options, pull.WithAssociationObserver(&pullActionAssociations{service: observations, original: original}))
			}

			// --timing / --profile-output share ONE perf collector, exactly like
			// push: the same recorder feeds the timing rollup, the JSON v1
			// profile document, and the optional JSONL trace sink. Off by
			// default — runCtx == cmd.Context() and every recorder is Nop.
			runCtx := cmd.Context()
			var timingCollector *perf.Collector
			profileEnabled := strings.TrimSpace(profileOutput) != ""
			if timing || profileEnabled {
				var traceSink *perf.JSONLTraceSink
				if traceFile != nil {
					traceSink = perf.NewJSONLTraceSink(traceFile)
				}
				if traceSink != nil {
					timingCollector = perf.NewCollectorWithOptions(nil, traceSink, perf.Options{Enabled: true})
				} else {
					timingCollector = perf.NewCollector()
				}
				runCtx = perf.ContextWithRecorder(cmd.Context(), timingCollector)
			}

			// The profile's own run span brackets the measured stages.
			profileStart := time.Now().UTC()
			var profileRunSpan perf.Span
			if profileEnabled {
				profileRunSpan = timingCollector.StartSpan(perf.StagePullRun, perf.Attributes{
					perf.AttrSelectionMode: pullSelectionMode(len(args) == 1, collectiveRefs, user),
				})
				runCtx = perf.ContextWithParentSpan(runCtx, profileRunSpan.ID())
			}

			runErr := func() error {
				if len(collectiveRefs) > 0 || user != "" {
					// One client, its pool sized to the concurrency, serves both
					// the listing driver and every worker's content read.
					client := newBulkPullVillageClient(creds, resolvedConcurrency)
					return runVillageTranscriptsPullCollectives(runCtx, cmd, db, client,
						villagePullPipelineWith(cmd, creds, db, client, options...),
						collectiveRefs,
						collectivePullFlags{Force: force, DryRun: dryRun, JSON: jsonOutput, Level: level, User: user, Concurrency: resolvedConcurrency, Original: &original, Observations: observations})
				}

				pipeline := villagePullPipeline(cmd, creds, db, options...)

				if dryRun && !jsonOutput && level != outputQuiet {
					fmt.Fprintf(cmd.ErrOrStderr(), "Dry run — no transcript will be written\n\n")
				}

				result, pullErr := pipeline.PullTranscript(runCtx, ref, pull.PullOptions{
					Force:  force,
					DryRun: dryRun,
				})
				printPullMetadataWarning(cmd, result)
				countSinglePullTranscript(runCtx, result, pullErr)

				if jsonOutput {
					if jErr := printPullJSON(cmd, ref, result, pullErr); jErr != nil {
						return jErr
					}
					return pullErr
				}

				if result != nil {
					printPullSummary(cmd, ref, result, dryRun, level)
				}
				// The pipeline error is already actionable (what/why/where/fix),
				// including the not-logged-in case naming `peasant village login` and
				// the compensation-failure case naming the orphan dir + --force.
				return pullErr
			}()

			// Close the profile run span over the measured stages. A failed pull
			// marks the run failed; the error text itself is never recorded
			// (it can carry paths or response bodies).
			profileEnd := time.Now().UTC()
			if profileRunSpan != nil {
				outcome := perf.OutcomeOK
				if runErr != nil {
					outcome = perf.OutcomeFailed
					timingCollector.Error(perf.StagePullRun, errors.New("Pull stages failed; inspect the command result before retrying affected transcripts"), nil)
				}
				profileRunSpan.End(outcome, nil)
			}

			// Emit the timing rollup (stderr) and per-run JSONL log before the
			// error return, so timing is reported on every real run.
			if timingCollector != nil && timing {
				if rollupErr := perf.WriteRollup(cmd.ErrOrStderr(), timingCollector.Rollup()); rollupErr != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: write timing rollup: %v\n", rollupErr)
				}
				if !dryRun {
					if logPath, logErr := writeTimingLog(timingCollector, stateDirOverride(cmd), "pull"); logErr != nil {
						fmt.Fprintf(cmd.ErrOrStderr(), "warning: write timing log: %v\n", logErr)
					} else if logPath != "" {
						fmt.Fprintf(cmd.ErrOrStderr(), "timing log written to %s\n", logPath)
					}
				}
			}

			// Write the JSON v1 profile file and its human summary on stderr.
			if profileEnabled {
				writtenTrace := ""
				if traceFile != nil {
					if err := traceFile.finish(profileTrace); err != nil {
						fmt.Fprintf(cmd.ErrOrStderr(), "warning: %v\n", err)
					} else {
						writtenTrace = profileTrace
					}
				}
				writePullProfile(cmd.ErrOrStderr(), timingCollector, profileOutput, writtenTrace, perf.ProfileRun{
					RunID:            fmt.Sprintf("pull-%s-%d", profileStart.Format("20060102T150405"), os.Getpid()),
					StartedAt:        profileStart,
					EndedAt:          profileEnd,
					ProfiledSubject:  "pull",
					SelectionMode:    pullSelectionMode(len(args) == 1, collectiveRefs, user),
					ConcurrencyLimit: bulkPullConcurrencyLimit(collectiveRefs, user, resolvedConcurrency),
				}, level != outputQuiet)
			}

			return runErr
		},
	}

	cmd.Flags().BoolVar(&force, "force", false, "Re-download and rewrite even when the local copy matches the served blob")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Report what would be pulled without writing anything")
	cmd.Flags().BoolVar(&jsonOutput, defaults.JSONFlagName, false, "Output as JSON instead of human-readable")
	cmd.Flags().BoolVar(&verbose, "verbose", false, "Show extra pull detail (peasant online host, pull directory, served-blob hash)")
	cmd.Flags().BoolVar(&quiet, "quiet", false, "Suppress the summary; print only errors and a final result line")
	cmd.Flags().StringArrayVar(&collectiveRefs, "collective", nil,
		"Pull every transcript a collective holds (a name, its UUID, or its /groups/<uuid> page URL). Repeatable; several values pull the union, each transcript once")
	cmd.Flags().StringVar(&user, "user", "",
		"Keep only the transcripts contributed by this peasant online account. Combine with --collective for one collective; alone, it spans every collective you can pull from")
	cmd.Flags().IntVar(&concurrency, "concurrency", pull.DefaultPullConcurrency,
		fmt.Sprintf("Bound how many transcript content reads a bulk pull (--collective/--user) runs in parallel (1 to %d); 1 reads serially in listed order", pull.MaxPullConcurrency))
	cmd.Flags().BoolVar(&timing, "timing", false, "Measure and report per-stage pull timing (negotiation, listing, skip-gate, per-transcript stages) to stderr, plus a per-run JSONL log under the state dir. Off by default.")
	cmd.Flags().StringVar(&profileOutput, "profile-output", "", "Write a local JSON v1 pull profile to this file (local diagnostic only, mode 0600). Parent directory must exist. Enables profiling; prints path and bottleneck hints to stderr unless --quiet. Works with --json and --timing.")
	cmd.Flags().StringVar(&profileTrace, "profile-trace", "", "Write an optional JSONL trace of profile events to this file (mode 0600). Requires --profile-output and a distinct regular-file destination with an existing parent. JSON records an opaque trace reference, not the path; the actual path is printed to stderr unless --quiet.")

	return cmd
}

// bulkPullConcurrencyLimit is the profile's concurrencyLimit: the resolved
// --concurrency for a bulk pull, and zero (omitted) for a single-transcript
// pull, which reads one transcript whatever the flag says.
func bulkPullConcurrencyLimit(collectiveRefs []string, user string, concurrency int) int {
	if len(collectiveRefs) == 0 && user == "" {
		return 0
	}
	return concurrency
}

// pullSelectionMode names the pull selection for the profile document. It is a
// coarse mode label (never the references themselves), mirroring push's
// selection-mode attribute.
func pullSelectionMode(explicitRef bool, collectiveRefs []string, user string) string {
	switch {
	case explicitRef:
		return "transcript"
	case len(collectiveRefs) > 0 && user != "":
		return "collectives+user"
	case len(collectiveRefs) > 0:
		return "collectives"
	case user != "":
		return "user"
	default:
		return ""
	}
}

// The pull stage/transcript span helpers and the error-to-outcome mapping are
// the exported internal/pull helpers (pull.StageSpan, pull.TranscriptSpan,
// pull.SpanOutcome): the pipeline and this command's collective driver record
// identically shaped spans from one classification.

// countSinglePullTranscript records the typed outcome of a single-transcript
// pull through pull.CountTranscripts, mirroring the per-transcript counting the
// bulk driver does from the same shared helper.
func countSinglePullTranscript(ctx context.Context, result *pull.PullResult, pullErr error) {
	var pulled, upToDate, failed int64
	switch {
	case pullErr != nil || result == nil:
		failed = 1
	case result.Status == pull.PullStatusUpToDate:
		upToDate = 1
	case result.Status == pull.PullStatusPulled:
		pulled = 1
	default:
		failed = 1
	}
	pull.CountTranscripts(ctx, pulled, upToDate, failed)
}

// jsonPullResult is the JSON-safe output for `village transcripts pull --json`.
type jsonPullResult struct {
	TranscriptID        string                                `json:"transcriptId"`
	FromURL             bool                                  `json:"fromUrl"`
	Status              string                                `json:"status"`
	DryRun              bool                                  `json:"dryRun,omitempty"`
	VillageHost         string                                `json:"villageHost,omitempty"`
	PullDir             string                                `json:"pullDir,omitempty"`
	ServedBlobHash      string                                `json:"servedBlobHash,omitempty"`
	License             string                                `json:"license,omitempty"`
	AnnotationCount     int                                   `json:"annotationCount"`
	Error               string                                `json:"error,omitempty"`
	AssociationMetadata *schema.PullAssociationMetadataResult `json:"associationMetadata,omitempty"`
}

// printPullJSON writes the pull result as JSON. The status is the typed
// PullStatus string (the single serialization boundary).
func printPullJSON(cmd *cobra.Command, ref pull.TranscriptRef, result *pull.PullResult, pullErr error) error {
	enc := json.NewEncoder(cmd.OutOrStdout())
	enc.SetIndent("", "  ")
	return enc.Encode(buildJSONPullResult(ref, result, pullErr))
}

// buildJSONPullResult maps one pull outcome onto the JSON shape, so the
// single-transcript and collective envelopes report a transcript identically.
func buildJSONPullResult(ref pull.TranscriptRef, result *pull.PullResult, pullErr error) jsonPullResult {
	out := jsonPullResult{
		TranscriptID: ref.ID.String(),
		FromURL:      ref.FromURL,
	}
	if result != nil {
		out.Status = result.Status.String()
		// Surface PullResult.DryRun so a machine consumer can distinguish a
		// would-pull (zero mutation) from an actual pull — the dry-run path returns
		// Status=pulled with identical PullDir/ServedBlobHash, so dryRun is the only
		// marker (the human banner is suppressed in --json mode).
		out.DryRun = result.DryRun
		out.VillageHost = result.VillageHost
		out.PullDir = result.PullDir
		out.ServedBlobHash = result.ServedBlobHash
		out.License = string(result.License)
		out.AnnotationCount = result.AnnotationCount
		out.AssociationMetadata = result.AssociationMetadata
	} else {
		out.Status = pull.PullStatusError.String()
	}
	if pullErr != nil {
		out.Error = pullErr.Error()
	}
	return out
}

func printPullMetadataWarning(cmd *cobra.Command, result *pull.PullResult) {
	if result == nil || result.AssociationMetadata == nil || result.AssociationMetadata.Warning == nil {
		return
	}
	issue := result.AssociationMetadata.Warning
	fmt.Fprintf(cmd.ErrOrStderr(), "warning: transcript %s content succeeded, but association metadata was not refreshed: %s\n  retry: %s\n", result.Ref.ID, village.RefusalsFrom(cmd.Context()).ForPeople(issue.Message), issue.Retry)
}

// printPullSummary writes the human-readable pull summary to stdout, routed by
// the resolved verbosity. The final result line is kept even under --quiet.
func printPullSummary(cmd *cobra.Command, ref pull.TranscriptRef, result *pull.PullResult, dryRun bool, level outputLevel) {
	w := cmd.OutOrStdout()

	verb := "pulled"
	if dryRun {
		verb = "would pull"
	}

	switch result.Status {
	case pull.PullStatusPulled:
		fmt.Fprintf(w, "%s transcript %s (%d annotation(s))\n", verb, ref.ID, result.AnnotationCount)
	case pull.PullStatusUpToDate:
		fmt.Fprintf(w, "transcript %s already up to date — nothing to pull\n", ref.ID)
	default:
		// Failure statuses surface via the returned error; print a terse line so
		// the typed outcome is still visible on stdout.
		fmt.Fprintf(w, "transcript %s: %s\n", ref.ID, result.Status)
	}

	if level == outputVerbose && result.Status == pull.PullStatusPulled {
		if result.VillageHost != "" {
			fmt.Fprintf(w, "  village: %s\n", result.VillageHost)
		}
		if result.PullDir != "" {
			fmt.Fprintf(w, "  dir:     %s\n", result.PullDir)
		}
		if result.ServedBlobHash != "" {
			fmt.Fprintf(w, "  hash:    %s\n", result.ServedBlobHash)
		}
		if result.License != "" {
			fmt.Fprintf(w, "  license: %s\n", result.License)
		}
	}
}
