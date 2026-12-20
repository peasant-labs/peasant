package harnesscheck

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ReportClient is the reporter's whole interaction surface with GitHub. The
// interface has no merge, approval or default-branch-write operation, so a
// reporter built on it cannot call one.
type ReportClient interface {
	FindOpenIssue(ctx context.Context, harness string, class IssueClass) (number int, found bool, err error)
	CreateIssue(ctx context.Context, title, body string, labels []string) (number int, err error)
	CommentIssue(ctx context.Context, number int, body string) error
	CloseIssue(ctx context.Context, number int) error

	FindOpenBumpPR(ctx context.Context, harness string) (number int, found bool, err error)
	ReadDefaultBranchFile(ctx context.Context, path string) ([]byte, error)
	WriteBumpBranch(ctx context.Context, harness string, files map[string][]byte, message string) (sha string, err error)
	CreateBumpPR(ctx context.Context, branch, title, body string) (number int, err error)
	UpdateBumpPR(ctx context.Context, number int, title, body string) error
	CommentBumpPR(ctx context.Context, number int, body string) error
}

// ReportOptions are the run-level inputs shared by every verdict.
type ReportOptions struct {
	RegistryPath   string
	RunURL         string
	UpstreamByHarn map[string]string
	Now            func() time.Time
}

// ReportOutcome records what the reporter did, for tests and logs.
type ReportOutcome struct {
	Harness         string
	CreatedIssues   []int
	CommentedIssues []int
	ClosedIssues    []int
	BumpPRNumber    int
	BumpPRAction    string // created | updated | none
	RegistryChanged bool
	Skipped         string
}

// Bump action names reported on ReportOutcome.
const (
	BumpActionNone    = "none"
	BumpActionCreated = "created"
	BumpActionUpdated = "updated"
)

// BumpBranch is the one bot-owned branch per harness.
func BumpBranch(harness string) string {
	return "harness-drift/" + harness
}

// ReportVerdict files exactly the verdict's issues, or opens/updates one bump
// pull request when the verdict passed. A non-passing verdict never touches
// the registry; a passing verdict writes only the bump branch and closes every
// open issue for the harness in both classes.
func ReportVerdict(ctx context.Context, verdict Verdict, client ReportClient, opts ReportOptions) (ReportOutcome, error) {
	outcome := ReportOutcome{Harness: verdict.Harness, BumpPRAction: BumpActionNone}
	if err := ValidateVerdict(verdict); err != nil {
		return outcome, fmt.Errorf("reporter: %w", err)
	}
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}
	upstream := ""
	if opts.UpstreamByHarn != nil {
		upstream = opts.UpstreamByHarn[verdict.Harness]
	}
	runURL := opts.RunURL

	if verdict.Outcome != RunPassed {
		for _, issue := range verdict.Issues {
			title, err := IssueTitle(verdict, issue.Class)
			if err != nil {
				return outcome, fmt.Errorf("reporter: %w", err)
			}
			body := IssueBody(verdict, issue.Class, upstream, runURL)
			labels := IssueLabels(verdict.Harness, issue.Class)
			existing, found, err := client.FindOpenIssue(ctx, verdict.Harness, issue.Class)
			if err != nil {
				return outcome, fmt.Errorf("reporter: find open %s issue for %s: %w", issue.Class, verdict.Harness, err)
			}
			if found {
				if err := client.CommentIssue(ctx, existing, body); err != nil {
					return outcome, fmt.Errorf("reporter: comment on issue #%d: %w", existing, err)
				}
				outcome.CommentedIssues = append(outcome.CommentedIssues, existing)
				continue
			}
			number, err := client.CreateIssue(ctx, title, body, labels)
			if err != nil {
				return outcome, fmt.Errorf("reporter: create %s issue: %w", issue.Class, err)
			}
			outcome.CreatedIssues = append(outcome.CreatedIssues, number)
		}
		return outcome, nil
	}

	// Passing verdict: only a full run with every required job complete may
	// move the registry. A corpus-only or incomplete run changes nothing.
	if !fullRunComplete(verdict) {
		outcome.Skipped = "verdict is not a full run with every required job complete; no bump pull request opened"
		return outcome, nil
	}
	prNumber, prFound, err := client.FindOpenBumpPR(ctx, verdict.Harness)
	if err != nil {
		return outcome, fmt.Errorf("reporter: find open bump pull request: %w", err)
	}
	registryBytes, err := client.ReadDefaultBranchFile(ctx, opts.RegistryPath)
	if err != nil {
		return outcome, fmt.Errorf("reporter: read registry from default branch: %w", err)
	}
	registry, err := ParseRegistry(registryBytes)
	if err != nil {
		return outcome, fmt.Errorf("reporter: parse default-branch registry: %w", err)
	}
	current := registry.Harnesses[verdict.Harness]
	if current.ValidatedThrough != verdict.Control.Version {
		return outcome, fmt.Errorf("reporter: stale verdict for %s: default-branch validated_through is %q, verdict control is %q; refusing to bump", verdict.Harness, current.ValidatedThrough, verdict.Control.Version)
	}
	if order, known := versionOrder(verdict.UnderTest.Version, current.ValidatedThrough); !known {
		if verdict.UnderTest.Version != current.ValidatedThrough {
			return outcome, fmt.Errorf("reporter: refusing to compare unrecognized versions %q and %q for %s", current.ValidatedThrough, verdict.UnderTest.Version, verdict.Harness)
		}
	} else if order < 0 {
		return outcome, fmt.Errorf("reporter: refusing to lower %s validated_through from %q to %q", verdict.Harness, current.ValidatedThrough, verdict.UnderTest.Version)
	}
	evidence := Evidence{
		Source:           EvidenceSourceVerdict,
		VerdictAt:        now().UTC().Format(time.RFC3339),
		CorpusDigest:     verdict.Corpus.Digest,
		AdapterVersion:   verdict.Adapter.AdapterVersion,
		IndexerVersion:   verdict.Adapter.IndexerVersion,
		RedactionVersion: verdict.Redaction.Version,
		ImageDigest:      verdict.Image.Digest,
		RunURL:           runURL,
	}
	if prFound {
		evidence.PullRequest = prNumber
	}
	updated, err := registry.UpdateValidated(verdict.Harness, verdict.UnderTest.Version, evidence)
	if err != nil {
		return outcome, fmt.Errorf("reporter: %w", err)
	}
	encoded, err := updated.Marshal()
	if err != nil {
		return outcome, fmt.Errorf("reporter: marshal registry: %w", err)
	}
	branch := BumpBranch(verdict.Harness)
	title := BumpTitle(verdict)
	body := BumpPRBody(verdict, runURL)
	files := map[string][]byte{opts.RegistryPath: encoded}
	message := fmt.Sprintf("harness: validate %s %s", verdict.Harness, verdict.UnderTest.Version)
	if _, err := client.WriteBumpBranch(ctx, verdict.Harness, files, message); err != nil {
		return outcome, fmt.Errorf("reporter: write bump branch: %w", err)
	}
	outcome.RegistryChanged = true
	if prFound {
		if err := client.UpdateBumpPR(ctx, prNumber, title, body); err != nil {
			return outcome, fmt.Errorf("reporter: update bump pull request: %w", err)
		}
		if err := client.CommentBumpPR(ctx, prNumber, fmt.Sprintf("New passing verdict for `%s %s` (run `%s`). The branch and pull request now carry this verdict.\n\n%s", verdict.Harness, verdict.UnderTest.Version, verdict.RunID, body)); err != nil {
			return outcome, fmt.Errorf("reporter: comment on bump pull request: %w", err)
		}
		outcome.BumpPRNumber = prNumber
		outcome.BumpPRAction = BumpActionUpdated
	} else {
		number, err := client.CreateBumpPR(ctx, branch, title, body)
		if err != nil {
			return outcome, fmt.Errorf("reporter: create bump pull request: %w", err)
		}
		// Record the pull request number the evidence block names, on the same
		// branch, then point the pull request at that final tree.
		evidence.PullRequest = number
		withNumber, err := registry.UpdateValidated(verdict.Harness, verdict.UnderTest.Version, evidence)
		if err != nil {
			return outcome, fmt.Errorf("reporter: %w", err)
		}
		encoded, err = withNumber.Marshal()
		if err != nil {
			return outcome, fmt.Errorf("reporter: marshal registry: %w", err)
		}
		if _, err := client.WriteBumpBranch(ctx, verdict.Harness, map[string][]byte{opts.RegistryPath: encoded}, message); err != nil {
			return outcome, fmt.Errorf("reporter: record pull request number on bump branch: %w", err)
		}
		outcome.BumpPRNumber = number
		outcome.BumpPRAction = BumpActionCreated
	}

	for _, class := range []IssueClass{ClassDrift, ClassDefect} {
		number, found, err := client.FindOpenIssue(ctx, verdict.Harness, class)
		if err != nil {
			return outcome, fmt.Errorf("reporter: find open %s issue for closing: %w", class, err)
		}
		if !found {
			continue
		}
		if err := client.CommentIssue(ctx, number, closingComment(verdict, runURL)); err != nil {
			return outcome, fmt.Errorf("reporter: comment on closing issue #%d: %w", number, err)
		}
		if err := client.CloseIssue(ctx, number); err != nil {
			return outcome, fmt.Errorf("reporter: close issue #%d: %w", number, err)
		}
		outcome.ClosedIssues = append(outcome.ClosedIssues, number)
	}
	return outcome, nil
}

func fullRunComplete(verdict Verdict) bool {
	for _, job := range []string{JobCorpus, JobControl, JobUnderTest} {
		record, ok := verdict.Jobs[job]
		if !ok || record.Status != JobStatusComplete {
			return false
		}
	}
	return true
}

func closingComment(verdict Verdict, runURL string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Passing verdict for `%s %s` (run `%s`, outcome `%s`) closes this issue.", verdict.Harness, verdict.UnderTest.Version, verdict.RunID, verdict.Outcome)
	if strings.TrimSpace(runURL) != "" {
		fmt.Fprintf(&b, " Run: %s", runURL)
	}
	return b.String()
}
