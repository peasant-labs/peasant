// Package privacyreview lets a person look at one session before it is
// published: what the redaction rules took out, what the check found, what an
// agent suggests, and what the person chose. It keeps the copy they look at, and
// says whether that copy may be published.
package privacyreview

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/loadedfiles"
	"github.com/peasant-labs/peasant/internal/privacycheck"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// Group is the step of the review an item belongs to. It is a closed set.
type Group string

const (
	GroupImages       Group = "images"
	GroupPasswords    Group = "possible_passwords"
	GroupEmails       Group = "emails"
	GroupLinks        Group = "links"
	GroupPersonal     Group = "personal_details"
	GroupOther        Group = "other"
	GroupInstructions Group = "instructions"
	GroupMemory       Group = "memory"
	GroupSuggestions  Group = "suggestions"
	// GroupRedacted holds what the rules redact, which a person can leave in.
	GroupRedacted Group = "redacted"
	// GroupAdded holds what the person redacted themselves.
	GroupAdded Group = "added"
)

// AllGroups is the closed set, in the order of the review.
var AllGroups = []Group{
	GroupImages, GroupPasswords, GroupEmails, GroupLinks, GroupPersonal, GroupOther,
	GroupInstructions, GroupMemory, GroupSuggestions, GroupRedacted, GroupAdded,
}

// Blocks reports whether an undecided item of the group stops a publish by
// hand. Only a possible password does.
func (g Group) Blocks() bool { return g == GroupPasswords }

func groupOf(code privacycheck.DecisionCode) Group {
	switch code {
	case privacycheck.DecisionImageFromTool, privacycheck.DecisionImageInText:
		return GroupImages
	case privacycheck.DecisionCredential, privacycheck.DecisionCredentialFile:
		return GroupPasswords
	case privacycheck.DecisionEmail:
		return GroupEmails
	case privacycheck.DecisionLink:
		return GroupLinks
	case privacycheck.DecisionPersonal:
		return GroupPersonal
	default:
		return GroupOther
	}
}

// Place is where an item is in the session.
type Place struct {
	EntryIndex int
	Role       schema.Role
	// Position is nil when the transcript does not show the entry.
	Position *push.TranscriptPosition
}

// Item is one thing a person can decide about.
type Item struct {
	// ID names the item in this review. It is not stored.
	ID        string
	SessionID string
	Group     Group
	// Kind says what the check found, such as credential_file. A redacted item
	// has the kind of what was redacted, such as emails.
	Kind string
	Rule string
	// Text is the exact text. A possible password is in it too, so it goes to
	// the person's own browser and nowhere else.
	Text string
	// Preview says what the item is without its value.
	Preview     string
	Replacement string
	Reason      string
	Agent       string
	Image       *Image
	Places      []Place
	// Decision is nil while the person has not decided.
	Decision *store.Decision
	// Always is true when a text is redacted in every transcript.
	Always bool

	texts []string
	turn  bool
	// lost is the choice an item asks about again.
	lost *store.RedactionChoice
}

// KindChangedMessage is an item about a message that held something the person
// redacted, and that reads differently now. Nothing is published before they
// answered: redact takes the message out whole, and leave in publishes it as it
// is now.
const KindChangedMessage = "changed_message"

// Blocks reports whether the item stops a publish by hand while it is
// undecided.
func (i Item) Blocks() bool { return i.Decision == nil && (i.Group.Blocks() || i.lost != nil) }

// rule names what found the item, for a choice about it.
func (i Item) rule() string { return cmp.Or(i.Rule, string(store.ChoiceText)) }

// Image is an image a person can decide about.
type Image struct {
	ID        redactchoice.ImageID
	MediaType string
	Bytes     int
	Tool      string
}

// SessionState is the part of a review that is about one session. A session is
// reviewed together with its subagent sessions, which travel with it.
type SessionState struct {
	ID             string
	Title          string
	Items          []Item
	AllImages      *store.Decision
	AttachedImages int
	NewMessages    int
	// Changed says that the reviewed part of the session, or the redaction
	// rules, are not what the person looked at.
	Changed bool

	review  store.SessionReview
	choices string
	keep    loadedfiles.Keep
}

// Review is what a person looks at.
type Review struct {
	SessionID string
	Sessions  []SessionState
	Agent     store.AgentState
	AgentName string
}

// NewMessages counts the messages that came after the reviewed copy.
func (r Review) NewMessages() int {
	total := 0
	for _, session := range r.Sessions {
		total += session.NewMessages
	}
	return total
}

// Undecided counts the items that stop a publish by hand.
func (r Review) Undecided() int {
	total := 0
	for _, session := range r.Sessions {
		for _, item := range session.Items {
			if item.Blocks() {
				total++
			}
		}
	}
	return total
}

// Lost says that something the person redacted reads differently now, so they
// have to answer again before anything is published.
func (r Review) Lost() bool {
	return slices.ContainsFunc(r.Sessions, func(s SessionState) bool {
		return slices.ContainsFunc(s.Items, func(item Item) bool { return item.lost != nil })
	})
}

// Changed says that something is not what the person looked at.
func (r Review) Changed() bool {
	return slices.ContainsFunc(r.Sessions, func(s SessionState) bool { return s.Changed })
}

var (
	// ErrUndecided says that a possible password has no decision yet.
	ErrUndecided = errors.New("a possible password is not decided yet, so nothing was published; redact it or leave it in, then publish")
	// ErrNoItem says that the review has no such item, for example because the
	// page shows an earlier one.
	ErrNoItem = errors.New("this item is not in the review any more; look at the session again")
	// ErrBlankText says that a person or an agent named no text.
	ErrBlankText = errors.New("the text to redact is blank")
	// ErrTextNotFound says that a text is nowhere in the reviewed copy.
	ErrTextNotFound = errors.New("this text is not in the session")
	// ErrPasswordAlways refuses to save a possible password in the settings.
	ErrPasswordAlways = errors.New("a possible password is not saved in the settings, because it would then be readable there; redact it in this session; nothing was changed")
	// ErrNoPlace says that an item is in no message, so there is nothing a choice
	// could be about.
	ErrNoPlace = errors.New("this text is in no message of the session, so nothing can be chosen for it; redact the message it came from; nothing was changed")
)

// Store is what a review needs of the store. *store.Store is one.
type Store interface {
	push.ReviewedInputReader
	StartSessionReview(ctx context.Context, id ingest.SessionID, policyDigest string, atMs int64) (store.SessionReview, error)
	SessionReview(ctx context.Context, id ingest.SessionID) (store.SessionReview, error)
	SetReviewPolicy(ctx context.Context, id ingest.SessionID, from, to string) error
	SetReviewOutput(ctx context.Context, id ingest.SessionID, policyDigest, choicesDigest, outputDigest string) error
	DeleteSessionReview(ctx context.Context, id ingest.SessionID) error
	ReviewChanges(ctx context.Context, id ingest.SessionID) (store.ReviewChanges, error)
	RedactionChoices(ctx context.Context, id ingest.SessionID, generationID string) ([]store.RedactionChoice, error)
	SaveRedactionChoices(ctx context.Context, id ingest.SessionID, generationID string, chosen, takenBack []store.RedactionChoice, atMs int64) error
	RedactionSuggestions(ctx context.Context, id ingest.SessionID, generationID string) ([]store.RedactionSuggestion, error)
	HasLostChoices(ctx context.Context, id ingest.SessionID) (bool, error)
	AddRedactionSuggestions(ctx context.Context, all []store.SessionSuggestions, atMs int64) (int, error)
	SetAgentState(ctx context.Context, id ingest.SessionID, state store.AgentState, agent string) error
	RedactionFindings(ctx context.Context, id ingest.SessionID, policyDigest string) (map[findings.Digest]findings.Record, error)
	StoreRedactedProjection(ctx context.Context, p store.RedactedProjection, records []findings.Record) error
}

// Rules are the settings a session is redacted with.
type Rules struct {
	Policy store.RedactionPolicy
	Fields config.PushFieldVisibility
	// Files holds the settings about the instruction and memory files an agent
	// loaded. The choices of a person about them are saved with the others.
	Files push.LoadedFilePolicy
}

// digest names the settings a review was made with. The settings about loaded
// files are beside the redaction policy and not in it: they decide what is
// published, and not what the rules find, so the stored findings stay.
func (r Rules) digest() (string, error) {
	policy, err := r.Policy.Digest()
	if err != nil {
		return "", err
	}
	files := r.Files.Setting
	return findings.DigestOf("peasant/review-policy/v1", policy, files.Instructions.String(), files.Memory.String()).String(), nil
}

func (r Rules) redactor() (redact.Redactor, error) {
	return redact.NewRedactor(r.Policy.Level, r.Policy.CustomPatterns, r.Policy.XDG)
}

// Options configure a Service.
type Options struct {
	// Rules returns the settings as they are now. They can change while a
	// review is open.
	Rules func() (Rules, error)
	// SaveAlways adds a text to the settings, so it is redacted in every
	// transcript. Nil refuses such a choice.
	SaveAlways func(ctx context.Context, text string) error
	// Subagents lists the subagent sessions that are published with a session.
	Subagents   func(ctx context.Context, id string) ([]string, error)
	OwnerEmails []string
	Now         func() time.Time
}

// Service runs reviews.
type Service struct {
	db   Store
	opts Options

	// What a copy holds does not depend on the choices, and reading a long
	// session takes a while, so the last ones read are kept.
	mu    sync.Mutex
	facts map[factsKey]*copyFacts
	order []factsKey
}

const keptCopies = 8

// New returns a Service.
func New(db Store, opts Options) (*Service, error) {
	if db == nil || opts.Rules == nil {
		return nil, errors.New("review a session before a publish: no store or no redaction settings were given; nothing was read")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Service{db: db, opts: opts, facts: map[factsKey]*copyFacts{}}, nil
}

func (s *Service) nowMs() int64 { return s.opts.Now().UnixMilli() }

func (s *Service) members(ctx context.Context, id string) ([]ingest.SessionID, error) {
	ids := []string{id}
	if s.opts.Subagents != nil {
		subagents, err := s.opts.Subagents(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("read the subagent sessions that are published with %s: %w", id, err)
		}
		ids = append(ids, subagents...)
	}
	members := make([]ingest.SessionID, len(ids))
	for i, raw := range ids {
		member, err := ingest.NewSessionID(raw)
		if err != nil {
			return nil, err
		}
		members[i] = member
	}
	return members, nil
}

// Start starts a review of the session as it is now, with its subagent
// sessions. The choices that were saved before still hold.
func (s *Service) Start(ctx context.Context, id string) (Review, error) {
	members, err := s.members(ctx, id)
	if err != nil {
		return Review{}, err
	}
	_, policyDigest, err := s.rules()
	if err != nil {
		return Review{}, err
	}
	for _, member := range members {
		if _, err := s.db.StartSessionReview(ctx, member, policyDigest, s.nowMs()); err != nil {
			return Review{}, err
		}
	}
	return s.Open(ctx, id)
}

// Open returns the review of a session as it stands. Without one it is
// store.ErrNoReview. A subagent session that came after the review started is a
// change of the reviewed content.
func (s *Service) Open(ctx context.Context, id string) (Review, error) {
	members, err := s.members(ctx, id)
	if err != nil {
		return Review{}, err
	}
	rules, policyDigest, err := s.rules()
	if err != nil {
		return Review{}, err
	}
	review := Review{SessionID: id}
	for i, member := range members {
		state, err := s.state(ctx, member, rules, policyDigest)
		if i > 0 && errors.Is(err, store.ErrNoReview) {
			state, err = SessionState{ID: string(member), Changed: true}, nil
		}
		if err != nil {
			return Review{}, err
		}
		if i == 0 {
			review.Agent, review.AgentName = state.review.AgentState, state.review.Agent
		}
		review.Sessions = append(review.Sessions, state)
	}
	return review, nil
}

// End ends the review of a session, for example after it was published. The
// choices stay.
func (s *Service) End(ctx context.Context, id string) error {
	members, err := s.members(ctx, id)
	if err != nil {
		return err
	}
	for _, member := range members {
		if err := s.db.DeleteSessionReview(ctx, member); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) rules() (Rules, string, error) {
	rules, err := s.opts.Rules()
	if err != nil {
		return Rules{}, "", err
	}
	digest, err := rules.digest()
	return rules, digest, err
}

func (s *Service) state(ctx context.Context, id ingest.SessionID, rules Rules, policyDigest string) (SessionState, error) {
	review, err := s.db.SessionReview(ctx, id)
	if err != nil {
		return SessionState{}, err
	}
	changes, err := s.db.ReviewChanges(ctx, id)
	if err != nil {
		return SessionState{}, err
	}
	choices, err := s.db.RedactionChoices(ctx, id, review.GenerationID)
	if err != nil {
		return SessionState{}, err
	}
	files, err := push.FileChoicesAmong(choices)
	if err != nil {
		return SessionState{}, err
	}
	keep := rules.Files.Keep(files)
	facts, err := s.copyFacts(ctx, id, review, rules, policyDigest, keep)
	if err != nil {
		return SessionState{}, err
	}
	// What the person redacted and reads differently now stays saved. It is an
	// item they have to answer, and until then nothing of the session is
	// published.
	lost := store.LostChoices(choices, facts.entries)
	set, err := store.RedactionSetOf(slices.DeleteFunc(slices.Clone(choices), func(c store.RedactionChoice) bool {
		return slices.ContainsFunc(lost, func(l store.RedactionChoice) bool { return l.ID == c.ID })
	}), facts.entries)
	if err != nil {
		return SessionState{}, err
	}
	suggestions, err := s.db.RedactionSuggestions(ctx, id, review.GenerationID)
	if err != nil {
		return SessionState{}, err
	}
	state := SessionState{
		ID: string(id), Title: facts.title, AttachedImages: facts.attached, NewMessages: changes.NewMessages,
		Changed: changes.Changed || review.PolicyDigest != policyDigest,
		review:  review, choices: set.Digest(store.NoRedactionChoices), keep: keep,
	}
	always := alwaysTexts(rules.Policy)
	if state.Items, err = facts.itemsWith(string(id), set, suggestions, always); err != nil {
		return SessionState{}, err
	}
	published := rules.Files.Result(files, facts.files)
	for i, item := range state.Items {
		if kind, ok := loadedKindOf(item.Group); ok {
			state.Items[i].Decision, state.Items[i].Reason = fileDecision(published, kind)
		}
	}
	for _, choice := range lost {
		item := Item{
			ID: itemID(string(id), GroupAdded, KindChangedMessage, fmt.Sprint(choice.ID)), SessionID: string(id), Group: GroupAdded,
			Kind: KindChangedMessage, Text: entryText(facts.visible, choice.WasIndex), lost: &choice,
		}
		if item.Text != "" {
			item.Places = []Place{facts.place(choice.WasIndex)}
		}
		state.Items = append(state.Items, item)
	}
	for _, choice := range choices {
		if choice.Kind == store.ChoiceAllImages {
			state.AllImages = &choice.Decision
		}
	}
	return state, nil
}

func alwaysTexts(policy store.RedactionPolicy) map[string]bool {
	texts := map[string]bool{}
	for _, pattern := range policy.CustomPatterns {
		if text, ok := (config.CustomPattern{ID: pattern.ID, Pattern: pattern.Pattern}).ExactText(); ok {
			texts[text] = true
		}
	}
	return texts
}

type factsKey struct {
	session    ingest.SessionID
	generation string
	policy     string
	fields     string
	keep       loadedfiles.Keep
}

// copyFacts is what one saved copy holds under one redaction policy, before any
// choice but the one about loaded files: what is left out is not in the review.
type copyFacts struct {
	title    string
	attached int
	// entries are the recorded ones, in which a saved choice names its place.
	// visible are the same entries without the loaded files that are left out.
	entries   []schema.SessionEntry
	visible   []schema.SessionEntry
	files     loadedfiles.Found
	positions map[int]push.TranscriptPosition
	items     []Item
	engine    redact.Redactor

	// What the entries read like with the choices applied, for the last set of
	// choices that was asked about.
	mu     sync.Mutex
	chosen string
	shown  map[int]string
}

// shownWith returns what readers see of an entry with the choices applied. It
// is made with the redactor of a publish, so the two cannot differ.
func (f *copyFacts) shownWith(redactor *redactchoice.Redactor, set redactchoice.Set) func(index int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if digest := set.Digest(store.NoRedactionChoices); f.shown == nil || f.chosen != digest {
		f.chosen, f.shown = digest, map[int]string{}
	}
	shown := f.shown
	return func(index int) string {
		if slices.Contains(set.Turns, index) {
			return ""
		}
		f.mu.Lock()
		text, known := shown[index]
		f.mu.Unlock()
		if !known {
			text = redactor.Text(entryTexts(f.visible, index))
			f.mu.Lock()
			shown[index] = text
			f.mu.Unlock()
		}
		return text
	}
}

func (s *Service) copyFacts(ctx context.Context, id ingest.SessionID, review store.SessionReview, rules Rules, policyDigest string, keep loadedfiles.Keep) (*copyFacts, error) {
	fields, err := json.Marshal(rules.Fields.Resolve())
	if err != nil {
		return nil, err
	}
	key := factsKey{id, review.GenerationID, policyDigest, string(fields), keep}
	s.mu.Lock()
	known := s.facts[key]
	s.mu.Unlock()
	if known != nil {
		return known, nil
	}
	facts, err := s.readCopy(ctx, id, rules, keep)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.facts[key] == nil {
		s.order = append(s.order, key)
	}
	s.facts[key] = facts
	if len(s.order) > keptCopies {
		delete(s.facts, s.order[0])
		s.order = s.order[1:]
	}
	return facts, nil
}

func (s *Service) readCopy(ctx context.Context, id ingest.SessionID, rules Rules, keep loadedfiles.Keep) (*copyFacts, error) {
	reviewed, err := push.LoadReviewedCopyWithFiles(ctx, s.db, string(id), false, push.LoadedFilePolicy{Now: push.FileChoicesFor(keep)})
	if err != nil {
		return nil, err
	}
	if err := push.ValidatePublicationInput(reviewed.Input); err != nil {
		return nil, err
	}
	engine, err := rules.redactor()
	if err != nil {
		return nil, err
	}
	facts := &copyFacts{
		entries: slices.Clone(reviewed.Recorded), visible: slices.Clone(reviewed.Input.Entries),
		files: reviewed.Input.LoadedFiles, positions: reviewed.Positions, engine: engine,
	}
	findingsPolicy, err := rules.Policy.Digest()
	if err != nil {
		return nil, err
	}
	redacted, err := s.redactedItems(ctx, id, facts, reviewed.Review.GenerationID, rules, findingsPolicy, engine)
	if err != nil {
		return nil, err
	}
	publication, err := push.BuildPublication(ctx, push.PublicationSource{
		Input: reviewed.Input, Detail: reviewed.Detail, Emit: defaults.PublishSchemaVersion, Fields: rules.Fields, Redactor: engine,
	})
	if err != nil {
		return nil, err
	}
	session, err := privacycheck.Read(string(id), publication, s.opts.OwnerEmails)
	if err != nil {
		return nil, err
	}
	facts.title, facts.attached = session.Title, session.AttachedImages
	facts.addFiles(string(id))
	facts.addImages(string(id), session)
	facts.addFindings(string(id), session)
	facts.items = append(facts.items, redacted...)
	return facts, nil
}

func (f *copyFacts) place(entryIndex int) Place {
	place := Place{EntryIndex: entryIndex}
	for _, entry := range f.entries {
		if entry.EntryIndex == entryIndex {
			place.Role = entry.Role
		}
	}
	if at, ok := f.positions[entryIndex]; ok {
		place.Position = &at
	}
	return place
}

func itemID(session string, group Group, parts ...string) string {
	sum := sha256.New()
	for _, part := range append([]string{session, string(group)}, parts...) {
		fmt.Fprintf(sum, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(sum.Sum(nil)[:16])
}

// addFiles adds an item for each kind of file the agent loaded, whether it is
// published or not. It names the files and holds none of their text.
func (f *copyFacts) addFiles(session string) {
	for _, kind := range []struct {
		group Group
		files loadedfiles.Kind
	}{{GroupInstructions, loadedfiles.Instructions}, {GroupMemory, loadedfiles.Memory}} {
		if names := f.files.Only(kind.files).List(); names != "" {
			f.items = append(f.items, Item{ID: itemID(session, kind.group, "files"), SessionID: session, Group: kind.group, Kind: string(kind.group), Preview: names})
		}
	}
}

// loadedKindOf is the kind of loaded file a group is about.
func loadedKindOf(group Group) (loadedfiles.Kind, bool) {
	switch group {
	case GroupInstructions:
		return loadedfiles.Instructions, true
	case GroupMemory:
		return loadedfiles.Memory, true
	}
	return "", false
}

// fileDecision is what a publish does with the files of one kind. It is nil while
// neither the person nor a setting decided. The reason says which files go
// although the choice about their kind includes them.
func fileDecision(published push.LoadedFilesResult, kind loadedfiles.Kind) (decided *store.Decision, reason string) {
	for _, part := range published.Kinds {
		switch {
		case part.Kind != kind:
		case part.Included:
			// Some of the files are published, so the choice shows.
			decided = new(store.DecisionLeaveIn)
		case part.Reason != "":
			decided = new(store.DecisionRedact)
			reason = "Also left out, because " + string(part.Reason) + ": " + part.Files.List()
		case part.Decided != push.DecidedByNobody:
			decided = new(store.DecisionRedact)
		}
	}
	return decided, reason
}

// fileChoiceOf is the kind of choice an item about loaded files takes.
func fileChoiceOf(group Group) (store.ChoiceKind, bool) {
	switch group {
	case GroupInstructions:
		return store.ChoiceInstructions, true
	case GroupMemory:
		return store.ChoiceMemory, true
	}
	return "", false
}

func (f *copyFacts) addImages(session string, check privacycheck.Session) {
	for _, image := range check.Images {
		id := redactchoice.ImageID(image.Digest)
		item := Item{
			ID: itemID(session, GroupImages, id.String()), SessionID: session, Group: GroupImages,
			Kind:  string(privacycheck.ImageDecision(image)),
			Image: &Image{ID: id, MediaType: image.MediaType, Bytes: image.Bytes, Tool: image.Tool},
		}
		for _, place := range image.Places {
			if place.EntryIndex >= 0 {
				item.Places = append(item.Places, f.place(place.EntryIndex))
			}
		}
		f.items = append(f.items, item)
	}
}

func (f *copyFacts) addFindings(session string, check privacycheck.Session) {
	for _, finding := range check.Findings {
		if finding.Advisory {
			continue
		}
		code := privacycheck.DecisionOf(finding)
		item := Item{
			SessionID: session, Group: groupOf(code), Kind: string(code), Rule: finding.Rule, Preview: finding.Preview,
			texts: finding.Texts, turn: len(finding.Texts) == 0,
		}
		item.ID = itemID(session, item.Group, finding.Rule, hex.EncodeToString(finding.Value[:]))
		for _, place := range finding.Places {
			if place.EntryIndex >= 0 {
				item.Places = append(item.Places, f.place(place.EntryIndex))
			}
		}
		if len(finding.Texts) > 0 {
			item.Text = finding.Texts[0]
		} else if item.turn = len(item.Places) > 0; !item.turn {
			continue // it is about no text and no message, so nothing can be chosen
		}
		f.items = append(f.items, item)
	}
}

// redactedItems lists what the rules take out of the entries. The rules read an
// entry once: the result is stored beside its text.
func (s *Service) redactedItems(ctx context.Context, id ingest.SessionID, facts *copyFacts, generationID string, rules Rules, policyDigest string, engine redact.Redactor) ([]Item, error) {
	recorder, err := push.NewFindingsRecorder(rules.Policy)
	if err != nil {
		return nil, err
	}
	stored, err := s.db.RedactionFindings(ctx, id, policyDigest)
	if err != nil {
		return nil, err
	}
	redacted, err := recorder.RedactEntries(facts.entries, stored)
	if err != nil {
		return nil, err
	}
	if redacted.Scanned > 0 {
		err := s.db.StoreRedactedProjection(ctx, store.RedactedProjection{
			SessionID: id, GenerationID: generationID, RedactionPolicyDigest: policyDigest, ChoicesDigest: store.NoRedactionChoices,
			RedactionLevel: rules.Policy.Level, RuleSetVersion: rules.Policy.RuleSetVersion, EngineIdentity: rules.Policy.EngineIdentity,
			OutputDigest: redacted.Output.String(), CreatedAtMs: s.nowMs(),
		}, redacted.Records)
		// A session that has grown is read from a newer copy, and only the
		// results of that one are stored.
		if err != nil && !errors.Is(err, store.ErrGenerationNotActive) {
			return nil, err
		}
	}
	byIndex := make(map[int]schema.SessionEntry, len(facts.entries))
	for _, entry := range facts.entries {
		byIndex[entry.EntryIndex] = entry
	}
	shown := make(map[int]schema.SessionEntry, len(facts.visible))
	for _, entry := range facts.visible {
		shown[entry.EntryIndex] = entry
	}
	type value struct{ rule, text string }
	index := map[value]int{}
	var items []Item
	for _, record := range redacted.Records {
		entry := byIndex[record.EntryIndex]
		for _, field := range store.AllEntryFields {
			source := field.Of(entry)
			for _, finding := range record.FindingsOf(string(field)) {
				if finding.Offset+finding.Length > len(source) {
					return nil, fmt.Errorf("list what the rules redact in session %s: a stored finding is outside its text; run `peasant harvest index --force` to read the session again", id)
				}
				text := source[finding.Offset : finding.Offset+finding.Length]
				if !strings.Contains(field.Of(shown[record.EntryIndex]), text) {
					continue // it was in a loaded file that is left out
				}
				key := value{finding.Rule, text}
				n, known := index[key]
				if !known {
					n = len(items)
					index[key] = n
					kind, err := privacycheck.HiddenKindOf(finding.Rule, finding.Category)
					if err != nil {
						return nil, err
					}
					items = append(items, Item{
						ID: itemID(string(id), GroupRedacted, finding.Rule, text), SessionID: string(id), Group: GroupRedacted, Kind: string(kind),
						Rule: finding.Rule, Text: text, texts: []string{text},
						Replacement: engine.Redact(text, []redact.Match{{Rule: finding.Rule, Category: finding.Category, Offset: 0, Length: len(text), MatchedText: text}}),
					})
				}
				items[n].Places = append(items[n].Places, facts.place(record.EntryIndex))
			}
		}
	}
	// A pattern of the person decides about its text, so a rule that finds the
	// same text is not a second question.
	own := map[string]bool{}
	for _, item := range items {
		own[item.Text] = own[item.Text] || redactchoice.OwnPattern(item.Rule)
	}
	return slices.DeleteFunc(items, func(item Item) bool { return own[item.Text] && !redactchoice.OwnPattern(item.Rule) }), nil
}

// itemsWith returns the items with what the person chose, and adds the
// suggestions and what the person redacted themselves.
func (f *copyFacts) itemsWith(session string, set redactchoice.Set, suggestions []store.RedactionSuggestion, always map[string]bool) ([]Item, error) {
	redactor, err := redactchoice.NewRedactor(f.engine, set)
	if err != nil {
		return nil, err
	}
	readers := f.shownWith(redactor, set)
	redacted, leftIn := decision(store.DecisionRedact), decision(store.DecisionLeaveIn)
	turnState := func(places []Place) *store.Decision {
		every := func(turns []int) bool {
			return len(places) > 0 && !slices.ContainsFunc(places, func(p Place) bool { return !slices.Contains(turns, p.EntryIndex) })
		}
		switch {
		case every(set.Turns):
			return redacted
		case every(set.KeepTurns):
			return leftIn
		}
		return nil
	}
	// The state of a text is what readers see of it, not what was chosen: a
	// passage around it can be redacted, or a pattern of the person can win over
	// their choice to leave it in.
	textState := func(item Item) *store.Decision {
		if len(item.texts) == 0 {
			return nil
		}
		seen := func(text string) bool {
			if len(item.Places) == 0 {
				return redactchoice.Holds(redactor.Text(text), text)
			}
			return slices.ContainsFunc(item.Places, func(p Place) bool { return redactchoice.Holds(readers(p.EntryIndex), text) })
		}
		if !slices.ContainsFunc(item.texts, seen) {
			chosen := !slices.ContainsFunc(item.texts, func(text string) bool { return !always[text] && !slices.Contains(set.Redact, text) })
			if item.Group == GroupRedacted && !chosen && len(set.Turns) == 0 {
				return nil // the rules redact it by themselves
			}
			return redacted
		}
		if !slices.ContainsFunc(item.texts, func(text string) bool { return !set.Leaves(text, item.rule()) }) {
			return leftIn
		}
		if state := turnState(item.Places); state != nil && *state == store.DecisionLeaveIn {
			return leftIn
		}
		return nil
	}
	imageState := func(id redactchoice.ImageID) *store.Decision {
		switch {
		case slices.Contains(set.Images, id) || set.AllImages && !slices.Contains(set.KeepImages, id):
			return redacted
		case slices.Contains(set.KeepImages, id):
			return leftIn
		}
		return nil
	}
	// shown holds the texts that are an item, in every form they are written in.
	shown := map[string]bool{}
	show := func(text string) {
		for _, form := range redactchoice.WrittenForms(text) {
			shown[form] = true
		}
	}
	items := make([]Item, 0, len(f.items)+len(suggestions))
	for _, item := range f.items {
		if _, ok := loadedKindOf(item.Group); ok {
			// The settings have a say in these, so state decides them.
		} else if item.Image != nil {
			item.Decision = imageState(item.Image.ID)
		} else if item.turn {
			item.Decision = turnState(item.Places)
		} else {
			item.Decision = textState(item)
		}
		item.Always = always[item.Text]
		for _, text := range item.texts {
			show(text)
		}
		items = append(items, item)
	}
	for _, suggestion := range suggestions {
		item := Item{
			ID: itemID(session, GroupSuggestions, fmt.Sprint(suggestion.ID)), SessionID: session, Group: GroupSuggestions,
			Kind: string(suggestion.Kind), Reason: suggestion.Reason, Agent: suggestion.Agent,
		}
		switch suggestion.Kind {
		case store.SuggestText:
			item.Text, item.texts = suggestion.Text, []string{suggestion.Text}
			item.Places = f.placesOf(suggestion.Text)
			item.Decision, item.Always = textState(item), always[suggestion.Text]
			show(suggestion.Text)
		case store.SuggestTurn:
			item.turn, item.Places = true, []Place{f.place(suggestion.EntryIndex)}
			item.Text = entryText(f.visible, suggestion.EntryIndex)
			item.Decision = turnState(item.Places)
		case store.SuggestImage:
			item.Image = &Image{ID: suggestion.Image}
			for _, known := range f.items {
				if known.Image != nil && known.Image.ID == suggestion.Image {
					item.Image, item.Places = known.Image, known.Places
				}
			}
			item.Decision = imageState(suggestion.Image)
		}
		items = append(items, item)
	}
	for _, text := range set.Redact {
		if !shown[text] {
			show(text)
			items = append(items, Item{
				ID: itemID(session, GroupAdded, "text", text), SessionID: session, Group: GroupAdded, Kind: string(store.ChoiceText),
				Text: text, texts: []string{text}, Places: f.placesOf(text), Decision: redacted, Always: always[text], Replacement: redactchoice.TextPlaceholder,
			})
		}
	}
	for _, turn := range set.Turns {
		items = append(items, Item{
			ID: itemID(session, GroupAdded, "turn", fmt.Sprint(turn)), SessionID: session, Group: GroupAdded, Kind: string(store.ChoiceTurn),
			Text: entryText(f.visible, turn), turn: true, Places: []Place{f.place(turn)}, Decision: redacted, Replacement: redactchoice.TextPlaceholder,
		})
	}
	slices.SortStableFunc(items, func(a, b Item) int {
		return cmp.Compare(slices.Index(AllGroups, a.Group), slices.Index(AllGroups, b.Group))
	})
	return items, nil
}

func decision(d store.Decision) *store.Decision { return &d }

func entryText(entries []schema.SessionEntry, index int) string {
	for _, entry := range entries {
		if entry.EntryIndex != index {
			continue
		}
		for _, field := range store.AllEntryFields {
			if text := field.Of(entry); text != "" {
				return text
			}
		}
	}
	return ""
}

// entryTexts returns every text of an entry.
func entryTexts(entries []schema.SessionEntry, index int) string {
	for _, entry := range entries {
		if entry.EntryIndex == index {
			var texts []string
			for _, field := range store.AllEntryFields {
				texts = append(texts, field.Of(entry))
			}
			return strings.Join(texts, "\n")
		}
	}
	return ""
}

func (f *copyFacts) placesOf(text string) []Place {
	var places []Place
	for _, entry := range f.visible {
		if slices.ContainsFunc(store.AllEntryFields, func(field store.EntryField) bool {
			return redactchoice.Holds(field.Of(entry), text)
		}) {
			places = append(places, f.place(entry.EntryIndex))
		}
	}
	return places
}
