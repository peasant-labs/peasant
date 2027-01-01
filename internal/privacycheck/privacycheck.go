// Package privacycheck says, before a session is published, what redaction hid
// in it, what a person has to decide about, and what nobody checked. It reads
// the two parts a publish uploads, built by the publish's own steps, and it
// changes and sends nothing. Every surface shows this result and adds no rule
// of its own.
package privacycheck

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/sessionreview"
	"github.com/peasant-labs/peasant/internal/title"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// ReasonCode says why a session cannot be published or checked. It is a closed
// set.
type ReasonCode string

const (
	ReasonInvalidID         ReasonCode = "invalid_session_id"
	ReasonNotStored         ReasonCode = "not_stored"
	ReasonSubagents         ReasonCode = "subagents_unreadable"
	ReasonNeedsIngest       ReasonCode = ReasonCode(push.NotReadyNeedsIngest)
	ReasonLatestAttemptKept ReasonCode = ReasonCode(push.NotReadyLatestAttemptKept)
	ReasonNoModelReply      ReasonCode = ReasonCode(push.NotReadyNoModelReply)
	ReasonTooLarge          ReasonCode = ReasonCode(push.NotReadyTooLargeToPublish)
	ReasonUnreadable        ReasonCode = "unreadable"
	ReasonBuildFailed       ReasonCode = "build_failed"
)

// AllReasonCodes is the closed set of reasons.
var AllReasonCodes = []ReasonCode{
	ReasonInvalidID, ReasonNotStored, ReasonSubagents, ReasonNeedsIngest, ReasonLatestAttemptKept,
	ReasonNoModelReply, ReasonTooLarge, ReasonUnreadable, ReasonBuildFailed,
}

// Reason is why a session cannot be published. Its words are fixed: a store or
// redaction error can quote what it failed on, and no check may carry content.
type Reason struct {
	SessionID string
	Code      ReasonCode
	// Size and Limit are set for ReasonTooLarge.
	Size, Limit string
}

// Text is the reason in words.
func (r Reason) Text() string {
	switch r.Code {
	case ReasonInvalidID:
		return "not a session id"
	case ReasonNotStored:
		return "the local store does not hold this session; check the id with `peasant sessions list --json`"
	case ReasonSubagents:
		return "its subagent sessions could not be read, and they travel with it when it is published"
	case ReasonNeedsIngest:
		return "the stored copy is not complete, for example only a bounded preview; run `peasant harvest index --force` to read the session again"
	case ReasonLatestAttemptKept:
		return "the newest copy of this session is not complete; run `peasant harvest index --force` to read the session again"
	case ReasonNoModelReply:
		return "it has no reply from a model yet, so there is nothing to publish"
	case ReasonTooLarge:
		if r.Size == "" {
			return "it is too large"
		}
		return fmt.Sprintf("it is too large, %s, and the limit is %s", r.Size, r.Limit)
	case ReasonUnreadable:
		return "the stored copy could not be read; run `peasant harvest index --force` to read the session again"
	default:
		return "what a publish would send could not be built; `peasant village push --dry-run --session <id>` says why"
	}
}

// Unchecked is something no check looks for. It is a closed set.
type Unchecked string

const (
	UncheckedNames       Unchecked = "names"
	UncheckedPlaces      Unchecked = "places"
	UncheckedFaces       Unchecked = "faces"
	UncheckedPrivateTalk Unchecked = "private_talk"
	UncheckedImageText   Unchecked = "text_in_images"
)

// DecisionCode names a kind of item a person decides about. It is a closed set.
type DecisionCode string

const (
	DecisionImageFromTool  DecisionCode = "image_from_tool"
	DecisionImageInText    DecisionCode = "image_in_text"
	DecisionCredential     DecisionCode = "possible_credential"
	DecisionCredentialFile DecisionCode = "credential_file"
	DecisionEmail          DecisionCode = "email_of_someone_else"
	DecisionLink           DecisionCode = "link_anyone_can_open"
	DecisionPersonal       DecisionCode = "possible_personal_detail"
	DecisionOther          DecisionCode = "possible_leftover"
	// RoutineMatch is the code of an advisory finding. It asks for no decision,
	// so it is never among a check's decisions.
	RoutineMatch DecisionCode = "routine_match"
)

// AllDecisionCodes is the closed set, in the order it is shown.
var AllDecisionCodes = []DecisionCode{
	DecisionImageFromTool, DecisionImageInText, DecisionCredential, DecisionCredentialFile,
	DecisionEmail, DecisionLink, DecisionPersonal, DecisionOther,
}

// DecisionOf returns what a finding asks a person to decide.
func DecisionOf(finding sessionreview.Finding) DecisionCode {
	if finding.Advisory {
		return RoutineMatch
	}
	switch finding.Kind {
	case sessionreview.KindCredentialAssignment:
		return DecisionCredential
	case sessionreview.KindCredentialFileOutput:
		return DecisionCredentialFile
	case sessionreview.KindForeignEmail:
		return DecisionEmail
	case sessionreview.KindShareableDocumentLink:
		return DecisionLink
	case sessionreview.KindRedactionResidue:
		switch {
		case slices.Contains(personalResidueRules, finding.Rule):
			return DecisionPersonal
		case slices.Contains(placeResidueRules, finding.Rule):
			return DecisionOther
		default:
			// A rule the redact module adds later counts as a possible credential
			// until it is listed: that is the most careful reading.
			return DecisionCredential
		}
	}
	return DecisionOther
}

// ImageDecision returns what an image asks a person to decide.
func ImageDecision(image sessionreview.Image) DecisionCode {
	if image.Tool != "" || image.ToolCallID != "" {
		return DecisionImageFromTool
	}
	return DecisionImageInText
}

// personalResidueRules are the residue rules for facts about a person, and
// placeResidueRules those for paths and project references.
var (
	personalResidueRules = []string{
		"residue_credit_card", "residue_email", "residue_ip_address", "residue_phone", "residue_ssn",
	}
	placeResidueRules = []string{
		"residue_docker_image_ref", "residue_ghcr_image_ref", "residue_github_actions_repo",
		"residue_gitlab_ci_project", "residue_go_module_path", "residue_npm_repo_url",
		"residue_unix_path", "residue_windows_path",
	}
)

// Decision counts the distinct items of one kind. Bytes is the approximate size
// of the images, and 0 for every other kind.
type Decision struct {
	Code  DecisionCode
	Items int
	Bytes int64
}

// Hidden counts the distinct values of one kind that redaction hid.
type Hidden struct {
	Kind  HiddenKind
	Items int
}

// Session is what the check found in one session. Findings and Images are empty
// when Reason is set.
type Session struct {
	ID    string
	Title string
	// TitleWithheld says that the title itself holds a finding, so it is not
	// shown.
	TitleWithheld  bool
	Reason         *Reason
	Findings       []sessionreview.Finding
	Images         []sessionreview.Image
	AttachedImages int
	hidden         hiddenValues
}

// Check is the result for one session and the subagent sessions published with
// it. Sessions holds the requested session first.
type Check struct {
	Sessions       []Session
	Reasons        []Reason
	Hidden         []Hidden
	Decisions      []Decision
	AttachedImages int
	NotChecked     []Unchecked
}

// Publishable reports whether the session and all its subagent sessions can be
// published.
func (c Check) Publishable() bool { return len(c.Reasons) == 0 }

// HiddenItems is the number of distinct values redaction hid.
func (c Check) HiddenItems() int {
	total := 0
	for _, hidden := range c.Hidden {
		total += hidden.Items
	}
	return total
}

// Store is what the check reads.
type Store interface {
	ingest.PublicationInputReader
	AllSessionIDs(context.Context) ([]string, error)
}

// Options says how a publish from this computer builds a session.
type Options struct {
	Redactor redact.Redactor
	Fields   config.PushFieldVisibility
	// Subagents returns the subagent sessions published with a session.
	Subagents func(ctx context.Context, id string) ([]string, error)
	// OwnerEmails are the addresses of the person who publishes.
	OwnerEmails []string
	// Files decides about the instruction and memory files the agent loaded.
	Files push.LoadedFilePolicy
}

// Checker checks sessions of one store. A session in two requested trees is
// read once.
type Checker struct {
	db      Store
	opts    Options
	titles  title.Pipeline
	known   map[string]bool
	checked map[string]Session
}

// New returns a Checker over the sessions db holds now.
func New(ctx context.Context, db Store, opts Options) (*Checker, error) {
	if opts.Redactor == nil {
		return nil, errors.New("check sessions before a publish: no redactor was given; nothing was read")
	}
	titles, err := title.Default()
	if err != nil {
		return nil, fmt.Errorf("check sessions before a publish: %w", err)
	}
	ids, err := db.AllSessionIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the stored sessions: %w", err)
	}
	known := make(map[string]bool, len(ids))
	for _, id := range ids {
		known[id] = true
	}
	return &Checker{db: db, opts: opts, titles: titles, known: known, checked: map[string]Session{}}, nil
}

// Check checks a session and every subagent session published with it. A
// session that cannot be published is a result with a Reason. An error is a run
// that stopped.
func (c *Checker) Check(ctx context.Context, id string) (Check, error) {
	members := []string{id}
	var treeReason *Reason
	if c.known[id] && c.opts.Subagents != nil {
		subagents, err := c.opts.Subagents(ctx, id)
		if err != nil {
			treeReason = &Reason{SessionID: id, Code: ReasonSubagents}
		}
		members = append(members, subagents...)
	}
	check := Check{NotChecked: []Unchecked{UncheckedNames, UncheckedPlaces, UncheckedFaces, UncheckedPrivateTalk}}
	if treeReason != nil {
		check.Reasons = append(check.Reasons, *treeReason)
	}
	for _, member := range members {
		session, ok := c.checked[member]
		if !ok {
			session = c.session(ctx, member)
			if err := ctx.Err(); err != nil {
				return Check{}, fmt.Errorf("check session %s before a publish: %w", member, err)
			}
			c.checked[member] = session
		}
		check.Sessions = append(check.Sessions, session)
		if session.Reason != nil {
			check.Reasons = append(check.Reasons, *session.Reason)
		}
	}
	check.summarize()
	return check, nil
}

// summarize counts over the whole tree. A value in two of its sessions is one
// item.
func (c *Check) summarize() {
	hidden := map[HiddenKind]int{}
	seenHidden := hiddenValues{}
	type item struct {
		code  DecisionCode
		rule  string
		value [sha256.Size]byte
	}
	seen := map[item]bool{}
	items := map[DecisionCode]Decision{}
	count := func(key item, bytes int) {
		if seen[key] {
			return
		}
		seen[key] = true
		decision := items[key.code]
		decision.Code = key.code
		decision.Items++
		decision.Bytes += int64(bytes)
		items[key.code] = decision
	}
	for _, session := range c.Sessions {
		c.AttachedImages += session.AttachedImages
		for value := range session.hidden {
			if _, ok := seenHidden[value]; !ok {
				seenHidden[value] = struct{}{}
				hidden[value.kind]++
			}
		}
		for _, image := range session.Images {
			count(item{code: ImageDecision(image), value: image.Digest}, image.Bytes)
		}
		for _, finding := range session.Findings {
			if !finding.Advisory {
				count(item{code: DecisionOf(finding), rule: finding.Rule, value: finding.Value}, 0)
			}
		}
	}
	for _, kind := range AllHiddenKinds {
		if hidden[kind] > 0 {
			c.Hidden = append(c.Hidden, Hidden{Kind: kind, Items: hidden[kind]})
		}
	}
	for _, code := range AllDecisionCodes {
		if decision, ok := items[code]; ok {
			c.Decisions = append(c.Decisions, decision)
		}
	}
	if slices.ContainsFunc(c.Sessions, func(s Session) bool { return len(s.Images) > 0 }) {
		c.NotChecked = append(c.NotChecked, UncheckedImageText)
	}
}

func (c *Checker) session(ctx context.Context, id string) Session {
	failed := func(code ReasonCode) Session {
		return Session{ID: id, Reason: &Reason{SessionID: id, Code: code}}
	}
	if _, err := ingest.NewSessionID(id); err != nil {
		return failed(ReasonInvalidID)
	}
	if !c.known[id] {
		return failed(ReasonNotStored)
	}
	input, detail, err := push.LoadPublicationInputWithFiles(ctx, c.db, id, ingest.SessionReadSelection{}, c.opts.Files)
	if err != nil {
		return failed(ReasonUnreadable)
	}
	redactor := newCountingRedactor(c.opts.Redactor)
	source := push.PublicationSource{
		Input: input, Detail: detail, Emit: defaults.PublishSchemaVersion,
		Fields: c.opts.Fields, Redactor: redactor, Titles: c.titles,
	}
	refused := func(err error) Session {
		session := Session{ID: id, Reason: buildReason(id, err)}
		session.name(push.PublicationTitle(source), c.reviewOptions())
		return session
	}
	if err := push.ValidatePublicationInput(input); err != nil {
		return refused(err)
	}
	publication, err := push.BuildPublication(ctx, source)
	if err != nil {
		return refused(err)
	}
	if redactor.err != nil {
		return failed(ReasonBuildFailed)
	}
	// What was recorded is not needed any more, and a long session is large.
	input, detail, source = ingest.PublicationInputBundle{}, nil, push.PublicationSource{}
	session, err := c.read(id, publication)
	if err != nil {
		return failed(ReasonBuildFailed)
	}
	session.hidden = redactor.values
	return session
}

func (c *Checker) reviewOptions() sessionreview.Options {
	return sessionreview.Options{OwnerEmails: c.opts.OwnerEmails}
}

// name sets the title, unless the title itself holds a finding.
func (s *Session) name(title string, opts sessionreview.Options) {
	if sessionreview.HoldsFinding(title, opts) {
		s.TitleWithheld = true
		return
	}
	s.Title = title
}

func (c *Checker) read(id string, publication *push.Publication) (Session, error) {
	return Read(id, publication, c.opts.OwnerEmails)
}

// Read checks one session as it would be sent. The redacted values are not
// counted: they are not in it.
func Read(id string, publication *push.Publication, ownerEmails []string) (Session, error) {
	opts := sessionreview.Options{OwnerEmails: ownerEmails}
	reviewer := sessionreview.NewReviewer(opts)
	entries := make([]schema.SessionEntry, len(publication.Request.Entries))
	for i, entry := range publication.Request.Entries {
		entries[i] = schema.SessionEntry(entry)
	}
	reviewer.Entries(entries)
	if err := reviewer.Document(sessionreview.Place{Part: sessionreview.PartDetails, EntryIndex: sessionreview.NoEntry}, publication.Transcript, entries); err != nil {
		return Session{}, err
	}
	session := Session{ID: id, AttachedImages: reviewer.AttachedImages()}
	// The rest of each entry, and the rest of the request.
	for _, entry := range entries {
		place := sessionreview.Place{Part: sessionreview.PartTranscript, EntryIndex: entry.EntryIndex, Role: entry.Role}
		entry.ContentPreview, entry.ToolInput, entry.ToolOutput = nil, nil, nil
		if err := documentOf(reviewer, place, entry); err != nil {
			return Session{}, err
		}
	}
	request := publication.Request
	request.Entries = nil
	if err := documentOf(reviewer, sessionreview.Place{Part: sessionreview.PartDetails, EntryIndex: sessionreview.NoEntry}, request); err != nil {
		return Session{}, err
	}
	session.Findings, session.Images = reviewer.Findings(), reviewer.Images()
	if quality := request.Quality; quality != nil && quality.TitleGenerated != nil {
		session.name(*quality.TitleGenerated, opts)
	}
	return session, nil
}

func documentOf(reviewer *sessionreview.Reviewer, place sessionreview.Place, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("read a published document for review: %w", err)
	}
	return reviewer.Document(place, raw, nil)
}

// buildReason words why a publish of the session is refused.
func buildReason(id string, err error) *Reason {
	reason := &Reason{SessionID: id, Code: ReasonBuildFailed}
	if code, ok := push.NotReadyReasonOf(err); ok && slices.Contains(AllReasonCodes, ReasonCode(code)) {
		reason.Code = ReasonCode(code)
	}
	var tooLarge *push.TooLargeToPublishError
	if errors.As(err, &tooLarge) {
		reason.Code = ReasonTooLarge
		reason.Size, reason.Limit = tooLarge.Sizes()
	}
	return reason
}
