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
	"maps"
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
	"github.com/peasant-labs/peasant/internal/sessionreview"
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

// groupOfHidden is the group of something that a rule redacts in one place and
// not in another.
func groupOfHidden(kind string) Group {
	switch privacycheck.HiddenKind(kind) {
	case privacycheck.HiddenKeys:
		return GroupPasswords
	case privacycheck.HiddenEmails:
		return GroupEmails
	case privacycheck.HiddenPersonal:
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

// Spot is one place of a text.
type Spot struct {
	// ID names the place by the message it stands in, and not by its number. So it
	// stays the same when the session grows, and an answer from a page that shows an
	// earlier copy never reaches another place. It is not stored.
	ID string
	Place
	// Before and After are the words around it.
	Before, After string
	// ByRule says that a rule redacts the text there, for example because of the
	// name before it. It is what a review starts with.
	ByRule bool
	// Likely says that it looks like a password there, or like something else that
	// a rule or the check finds. A list of the places starts with these ticked.
	Likely bool
	// Redacted says that readers do not see it there now, and LeftIn that the
	// person left in this place of a text that is redacted.
	Redacted, LeftIn bool
	// Text is the text of the item that stands there. Most items have one.
	Text string

	anchor redactchoice.Anchor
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
	// Spots are the single places of the text, for an item whose text can be left
	// in at some of them. More than one can be in the same entry.
	Spots []Spot
	// Decision is nil while the person has not decided.
	Decision *store.Decision
	// Always is true when a text is redacted in every transcript.
	Always bool
	// OtherSessions counts the other sessions of the review that hold a text the
	// person redacted. It is redacted in them too.
	OtherSessions int

	texts []string
	turn  bool
	// secret is true for a password or a key that is redacted wherever it stands.
	secret bool
	// checked is true for what the check found, and live while it finds it in
	// what is sent with the choices applied.
	checked, live bool
	// foundIn are the entries where the check found it.
	foundIn []int
	// added is true for what it finds only with the choices applied.
	added bool
	// standing says of each missing redaction whether its text is still somewhere
	// in the transcript.
	standing []bool
	// missing are the redactions a KindMissing or KindForgotten item is about.
	missing []store.RedactionChoice
}

// KindMissing is the item that says that something the person redacted is not
// where it was. It has no text and no place, because what stands there now can
// be anything. Nothing is published before the person looked at the session and
// answered. Redact keeps the redactions and goes on with the session as it is
// now, and leave in ends them.
const KindMissing = "missing"

// KindForgotten is the item that says that Peasant does not know any more which
// short texts the person redacted, because the session was pruned. They redact
// them again, and then say that they are done.
const KindForgotten = "forgotten"

// holds reports whether an item is one that keeps every publish back.
func (i Item) holds() bool { return i.Kind == KindMissing || i.Kind == KindForgotten }

// Blocks reports whether the item stops a publish by hand while it is
// undecided.
func (i Item) Blocks() bool { return i.Decision == nil && (i.Group.Blocks() || i.holds()) }

// rule names what found the item, for a choice about it. A secret that is left
// in is left in for every rule, so no other one asks about it again.
func (i Item) rule() string {
	if i.secret {
		return ""
	}
	return cmp.Or(i.Rule, redactchoice.NoRule)
}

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
	// Files are the kinds of files that the agent loaded. Items has one for each
	// of them too, with the answer that counts.
	Files []LoadedFiles
	// Changed says that the reviewed part of the session, or the redaction
	// rules, are not what the person looked at.
	Changed bool

	review  store.SessionReview
	choices store.RedactionChoices
	set     redactchoice.Set
	facts   *copyFacts
}

// LoadedFiles is one kind of file that the agent loaded by itself.
type LoadedFiles struct {
	// Group is GroupInstructions or GroupMemory.
	Group Group
	// Names are the file names without folders that say nothing about a person, and
	// Count is the number of all files.
	Names []string
	Count int
	// Choice is what the person said about this session, and Setting what the
	// settings always do. Each is nil when it says nothing.
	Choice, Setting *store.Decision
}

// FileText is a loaded file as the page of this computer shows it.
type FileText struct {
	Group Group
	// Name is "" for a file whose name could say something about a person.
	Name string
	Text string
	// Turn is the turn in which the agent loaded it, and nil when the transcript
	// does not show where.
	Turn *int
}

// Review is what a person looks at.
type Review struct {
	SessionID string
	StartedAt time.Time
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

// Missing says that something the person redacted is not where it was, or was
// forgotten, so they have to look again before anything is published.
func (r Review) Missing() bool {
	return slices.ContainsFunc(r.Sessions, func(s SessionState) bool {
		return slices.ContainsFunc(s.Items, func(item Item) bool { return item.holds() })
	})
}

// countOtherSessions sets OtherSessions on what the person redacted.
func (r Review) countOtherSessions() {
	for at, state := range r.Sessions {
		for i := range state.Items {
			item := &state.Items[i]
			redacted := func(text string) bool {
				return state.set.Redacts(text, item.turn) || !item.turn && state.set.IsSecret(text)
			}
			if item.holds() || item.Image != nil || !slices.ContainsFunc(item.texts, redacted) {
				continue
			}
			for other, session := range r.Sessions {
				if other != at && session.facts != nil && slices.ContainsFunc(item.texts, func(text string) bool {
					named := session.set.Key.Text(text, item.turn)
					if !state.set.Redacts(text, item.turn) {
						return redacted(text) && slices.ContainsFunc(session.facts.texts, func(in string) bool { return session.set.Key.HoldsSecret(in, named) })
					}
					return session.set.Key.First(named, session.facts.texts) != ""
				}) {
					item.OtherSessions++
				}
			}
		}
	}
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
	// ErrNoLetter refuses a text of signs only. The JSON of a tool is made of
	// them, and could not be read any more.
	ErrNoLetter = errors.New("a text to redact needs a letter or a digit; nothing was changed")
	// ErrForgotten refuses to redact what Peasant does not know any more.
	ErrForgotten = errors.New("Peasant does not know which short texts you redacted here before the session was pruned; redact each of them again, then say that you are done; nothing was changed")
	// ErrNotDone refuses the end of a review in which something is open.
	ErrNotDone = errors.New("something in this review still needs your decision; decide about it, then say that you are done; nothing was changed")
	// ErrTextNotFound says that a text is nowhere in the reviewed copy.
	ErrTextNotFound = errors.New("this text is not in the session")
	// ErrPasswordAlways refuses to save a possible password in the settings.
	ErrPasswordAlways = errors.New("a possible password is not saved in the settings, because it would then be readable there; redact it in this session; nothing was changed")
	// ErrNoPlaces refuses single places for an answer that does not redact an item.
	ErrNoPlaces = errors.New("single places can only be left in of an item that you redact in this session; nothing was changed")
	// ErrRedactionStays refuses to take a redaction back without a decision.
	ErrRedactionStays = errors.New("this is redacted until you leave it in; nothing was changed")
	// ErrCannotPublish refuses a choice after which the session could not be
	// published any more.
	ErrCannotPublish = errors.New("the session could not be published any more if this were redacted; nothing was changed")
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
	RedactionKey() redactchoice.Key
	RedactionChoices(ctx context.Context, id ingest.SessionID) (store.RedactionChoices, error)
	StandingRedactions(ctx context.Context, id ingest.SessionID, choices []store.RedactionChoice) ([]bool, error)
	MissingRedactions(ctx context.Context, id ingest.SessionID, choices []store.RedactionChoice, entries []schema.SessionEntry) ([]store.RedactionChoice, error)
	SaveRedactionChoices(ctx context.Context, decided []store.SessionChoices, atMs int64) error
	TranscriptSessions(ctx context.Context, id ingest.SessionID) ([]ingest.SessionID, error)
	NoteRedactionPlaces(ctx context.Context, id ingest.SessionID) error
	RedactionSuggestions(ctx context.Context, id ingest.SessionID, generationID string) ([]store.RedactionSuggestion, error)
	RedactionHold(ctx context.Context, id ingest.SessionID) (reason, err error)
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

// ChildReader reads the direct subagent sessions of a session.
type ChildReader interface {
	ChildSessionsForParent(ctx context.Context, parentID string) ([]store.ChildSessionRow, error)
}

// SubagentsOf lists every subagent session under a session, for
// Options.Subagents.
func SubagentsOf(db ChildReader) func(ctx context.Context, id string) ([]string, error) {
	return func(ctx context.Context, id string) ([]string, error) {
		seen, found := map[string]bool{id: true}, []string{id}
		for at := 0; at < len(found); at++ {
			children, err := db.ChildSessionsForParent(ctx, found[at])
			if err != nil {
				return nil, err
			}
			for _, child := range children {
				if !seen[child.SessionID] {
					seen[child.SessionID] = true
					found = append(found, child.SessionID)
				}
			}
		}
		return found[1:], nil
	}
}

// AgentPrompt is what a person gives any agent, so that it reads the session and
// hands in suggestions.
func AgentPrompt(id string) string {
	return "Run `peasant sessions suggest --session " + id + "` and do what it prints."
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
		if err := s.db.NoteRedactionPlaces(ctx, member); err != nil {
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
			review.StartedAt = time.UnixMilli(state.review.ReviewedAtMs).UTC()
		}
		review.Sessions = append(review.Sessions, state)
	}
	review.countOtherSessions()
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
	choices, err := s.db.RedactionChoices(ctx, id)
	if err != nil {
		return SessionState{}, err
	}
	set := choices.Set(s.db.RedactionKey())
	files := push.SavedFileChoices(set)
	facts, err := s.copyFacts(ctx, id, review, changes.Active, rules, policyDigest, rules.Files.Keep(files))
	if err != nil {
		return SessionState{}, err
	}
	set = facts.asShown(store.PlacesIn(set, facts.input))
	missing, err := s.db.MissingRedactions(ctx, id, choices.Held(), facts.saved)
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
		review:  review, choices: choices, set: set, facts: facts,
	}
	found, err := facts.findingsWith(string(id), set, s.opts.OwnerEmails)
	if err != nil {
		return SessionState{}, err
	}
	if state.Items, err = facts.itemsWith(string(id), found, set, suggestions, alwaysTexts(rules.Policy)); err != nil {
		return SessionState{}, err
	}
	state.Files = facts.loadedFiles(files, rules.Files.Setting)
	published := rules.Files.Result(files, facts.files)
	for i, item := range state.Items {
		if kind, ok := loadedKindOf(item.Group); ok {
			state.Items[i].Decision, state.Items[i].Reason = fileDecision(published, kind)
		}
	}
	var forgotten []store.RedactionChoice
	missing = slices.DeleteFunc(missing, func(choice store.RedactionChoice) bool {
		if choice.Text.IsForgotten() {
			forgotten = append(forgotten, choice)
			return true
		}
		return false
	})
	hold := func(kind string, lost []store.RedactionChoice) {
		if len(lost) > 0 {
			state.Items = append(state.Items, Item{ID: itemID(string(id), GroupAdded, kind), SessionID: string(id), Group: GroupAdded, Kind: kind, missing: lost})
		}
	}
	hold(KindMissing, missing)
	hold(KindForgotten, forgotten)
	for _, choice := range choices.Own {
		if choice.Kind == store.ChoiceAllImages {
			state.AllImages = &choice.Decision
		}
	}
	return state, nil
}

// alwaysTexts reports whether a text is redacted in every transcript, however it
// is written.
func alwaysTexts(policy store.RedactionPolicy) func(text string) bool {
	return func(text string) bool {
		return slices.ContainsFunc(redactchoice.Forms(text), func(form string) bool {
			return slices.ContainsFunc(policy.CustomPatterns, func(pattern redact.UserPattern) bool { return config.IsExactText(pattern, form) })
		})
	}
}

type factsKey struct {
	session    ingest.SessionID
	generation string
	policy     string
	fields     string
	// active is the copy the session has now. Its title is shown.
	active string
	keep   loadedfiles.Keep
}

// copyFacts is what one saved copy holds under one redaction policy, before any
// choice but the one about loaded files: what is left out is not in the review.
type copyFacts struct {
	title    string
	attached int
	entries  []schema.SessionEntry
	// saved are the entries with the loaded files, as the store holds them. The
	// store looks in them for what the person redacted, whatever they chose about
	// the files, so a choice names a message as it reads there.
	saved []schema.SessionEntry
	files loadedfiles.Found
	// contents are the texts of those files.
	contents []loadedfiles.Content
	texts    []string
	// textOf holds the entry of each of the texts, and before what stands before
	// each in the saved entries.
	textOf []int
	before []string
	// input is what the copy was read from, with the saved entries, and details what is sent beside the
	// entries, before any choice.
	input   ingest.PublicationInputBundle
	details schema.AuthoritativePublishRequest
	// recorded is the published transcript before the rules, and ruled after
	// them, both without any choice.
	recorded, ruled any
	positions       map[int]push.TranscriptPosition
	items           []Item
	// extras holds the data beside each entry after the rules.
	extras map[int]string
	engine ingest.TextRedactor

	// What the copy reads like with the choices applied, for the last set of
	// choices that was asked about.
	mu       sync.Mutex
	chosen   string
	readings map[string]redactchoice.Reading
	found    []Item
	// titleSent is the title with the choices applied.
	titleSent string
	// invalid says why nothing could be published with the choices applied.
	invalid error
	// holding keeps placesOf.
	holding map[string][]Place
	// ruledAt keeps ruledPlaces.
	ruledAt map[string]redactchoice.RuledPlaces
}

func (f *copyFacts) sentTitle() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.titleSent
}

func newCopyFacts(entries []schema.SessionEntry, positions map[int]push.TranscriptPosition, engine ingest.TextRedactor) *copyFacts {
	facts := &copyFacts{entries: entries, saved: entries, positions: positions, engine: engine}
	for _, entry := range entries {
		for _, text := range redactchoice.TextsOf(entry) {
			facts.texts, facts.textOf = append(facts.texts, text), append(facts.textOf, entry.EntryIndex)
		}
	}
	facts.before = redactchoice.Before(facts.texts)
	return facts
}

// setSaved sets the entries with the loaded files. What stands before a text is
// read from them, because a publish looks for the single places there.
func (f *copyFacts) setSaved(saved []schema.SessionEntry) {
	f.saved = saved
	var texts []string
	first := make([]int, len(saved))
	for i, entry := range saved {
		first[i] = len(texts)
		texts = append(texts, redactchoice.TextsOf(entry)...)
	}
	before := append(redactchoice.Before(texts), "")
	f.before = nil
	for i, entry := range f.entries {
		for at := range redactchoice.TextsOf(entry) {
			f.before = append(f.before, before[min(first[i]+at, len(texts))])
		}
	}
}

// asShown returns the set with each choice about a whole message also about the
// message as it reads without the loaded files.
func (f *copyFacts) asShown(set redactchoice.Set) redactchoice.Set {
	set.Redact, set.LeaveIn = slices.Clone(set.Redact), slices.Clone(set.LeaveIn)
	redact, leaveIn := set.Redact, set.LeaveIn
	f.eachWithoutFiles(func(shown, saved string) {
		name, text := set.Key.Name(saved), set.Key.Text(shown, true)
		for _, one := range redact {
			if one.Whole && one.Name == name {
				set.Redact = append(set.Redact, text)
			}
		}
		for _, one := range leaveIn {
			if one.Whole && one.Name == name {
				set.LeaveIn = append(set.LeaveIn, redactchoice.LeftIn{Text: text, Rule: one.Rule})
			}
		}
	})
	return set
}

// asSaved returns the texts of whole messages as the store holds them.
func (f *copyFacts) asSaved(texts []string) []string {
	texts = slices.Clone(texts)
	f.eachWithoutFiles(func(shown, saved string) {
		for i := range texts {
			if texts[i] == shown {
				texts[i] = saved
			}
		}
	})
	return texts
}

// eachWithoutFiles calls is with every text that reads differently because a
// loaded file is left out, and with the text the store holds.
func (f *copyFacts) eachWithoutFiles(is func(shown, saved string)) {
	for i, entry := range f.entries {
		saved := redactchoice.TextsOf(f.saved[i])
		for at, shown := range redactchoice.TextsOf(entry) {
			if at < len(saved) && shown != saved[at] {
				is(shown, saved[at])
			}
		}
	}
}

// onlyShown reports whether a text is in the session only because a loaded file
// is left out. A passage over the line in its place is such a text.
func (f *copyFacts) onlyShown(text string) bool {
	return !slices.ContainsFunc(f.saved, func(entry schema.SessionEntry) bool {
		return slices.ContainsFunc(redactchoice.TextsOf(entry), func(saved string) bool { return redactchoice.Holds(saved, text) })
	})
}

// with forgets what was read with other choices. It is called with mu held.
func (f *copyFacts) with(set redactchoice.Set) {
	if digest := set.Digest(store.NoRedactionChoices); f.readings == nil || f.chosen != digest {
		f.chosen, f.readings, f.found = digest, map[string]redactchoice.Reading{}, nil
	}
}

// readWith returns what readers see of a text with the choices applied. It is
// made with the redactor of a publish, so the two cannot differ.
func (f *copyFacts) readWith(redactor *redactchoice.Redactor, set redactchoice.Set) func(text string) redactchoice.Reading {
	f.mu.Lock()
	f.with(set)
	f.mu.Unlock()
	return func(text string) redactchoice.Reading {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.with(set)
		reading, known := f.readings[text]
		if !known {
			reading = redactor.Read(text)
			f.readings[text] = reading
		}
		return reading
	}
}

// findingsWith returns the items of the copy with what the check finds in what is
// sent with the choices applied. A choice can make something the check knows,
// such as a password with an address in it that the person left in. Only the
// messages that a choice changes are checked again, with the redactor of a
// publish, so the answer is the one a publish gives.
func (f *copyFacts) findingsWith(session string, set redactchoice.Set, ownerEmails []string) ([]Item, error) {
	if set.Empty() {
		return f.items, nil
	}
	redactor, err := redactchoice.NewRedactor(f.engine, set)
	if err != nil {
		return nil, err
	}
	read := f.readWith(redactor, set)
	f.mu.Lock()
	known := f.found
	f.mu.Unlock()
	if known != nil {
		return known, nil
	}
	changed := f.changedBy(redactor, set)
	details, err := f.detailsWith(redactor, set)
	if err != nil {
		return nil, err
	}
	without, err := set.RedactMessages(f.entries)
	if err != nil {
		return nil, err
	}
	for i, entry := range f.entries {
		if !changed[entry.EntryIndex] {
			continue
		}
		entry.Extra = without[i].Extra // a message that is redacted whole has none
		for _, text := range []**string{&entry.ContentPreview, &entry.ToolInput, &entry.ToolOutput} {
			if *text != nil {
				result := read(**text).Result()
				*text = &result
			}
		}
		if entry.Extra != nil {
			extra, err := push.RedactEntryExtra(redactor, entry.Extra)
			if err != nil {
				return nil, err
			}
			entry.Extra = extra
		}
		details.Entries = append(details.Entries, schema.AuthoritativeSessionEntry(entry))
	}
	transcript, err := json.Marshal(f.transcriptWith(redactor, set))
	if err != nil {
		return nil, err
	}
	invalid := push.ValidateParts(details, transcript)
	check, err := privacycheck.Read(session, &push.Publication{Request: details, Transcript: transcript}, ownerEmails)
	if err != nil {
		return nil, err
	}
	found := slices.Clone(f.items)
	for i := range found {
		found[i].live = found[i].checked && slices.ContainsFunc(found[i].Places, func(place Place) bool { return !changed[place.EntryIndex] })
	}
	for _, item := range f.findingsOf(session, check) {
		if at := sameFinding(found, item); at >= 0 {
			found[at].addFinding(item)
			continue
		}
		item.added = true
		found = append(found, item)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.with(set)
	f.invalid = invalid
	if f.found = found; details.Quality != nil && details.Quality.TitleGenerated != nil {
		f.titleSent = *details.Quality.TitleGenerated
	}
	return found, nil
}

// changedBy returns the entries that the choices change, and those of the same
// tool call: its input and its output are checked together.
func (f *copyFacts) changedBy(redactor *redactchoice.Redactor, set redactchoice.Set) map[int]bool {
	changed, calls := map[int]bool{}, map[string]bool{}
	for _, item := range f.items {
		// The text of what the check found is one the rules have been over, so what
		// the person redacted can be in it and not in the message as recorded.
		if item.Group == GroupRedacted && set.Leaves(item.Text, item.Rule, false) || item.checked && slices.ContainsFunc(item.texts, redactor.Finds) {
			for _, place := range item.Places {
				changed[place.EntryIndex] = true
			}
		}
	}
	for _, entry := range f.entries {
		texts := redactchoice.TextsOf(entry)
		if entry.Extra != nil {
			texts = append(texts, *entry.Extra)
		}
		if changed[entry.EntryIndex] || slices.ContainsFunc(texts, redactor.Finds) {
			changed[entry.EntryIndex] = true
			if entry.ToolCallID != nil {
				calls[*entry.ToolCallID] = true
			}
		}
	}
	for _, entry := range f.entries {
		if entry.ToolCallID != nil && calls[*entry.ToolCallID] {
			changed[entry.EntryIndex] = true
		}
	}
	// The check names one place of a text that the data beside another message says
	// too. When that place reads differently now, the other one is still a question.
	for _, item := range f.items {
		if !item.checked || !slices.ContainsFunc(item.Places, func(place Place) bool { return changed[place.EntryIndex] }) {
			continue
		}
		for index, extra := range f.extras {
			if !changed[index] && slices.ContainsFunc(item.texts, func(text string) bool { return redactchoice.Holds(extra, text) }) {
				changed[index] = true
			}
		}
	}
	return changed
}

// addTranscript keeps the published transcript. The rules read its texts apart
// from the entries, and can leave something in the one that is gone in the other.
func (f *copyFacts) addTranscript(reviewed *push.ReviewedCopy, rules Rules, published []byte) error {
	input := reviewed.Input
	meta := input.Metadata
	content, err := push.BuildPublishTranscriptContent(reviewed.Detail, &meta, input.Entries, defaults.PublishSchemaVersion, rules.Fields, input.SessionOrigin, input.UnreadParts)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(content)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &f.recorded); err != nil {
		return err
	}
	if err := json.Unmarshal(published, &f.ruled); err != nil {
		return err
	}
	return nil
}

// transcriptWith returns the published transcript with the choices applied. The
// rules read a string again only when a choice is about it.
func (f *copyFacts) transcriptWith(redactor *redactchoice.Redactor, set redactchoice.Set) any {
	var leftIn []string
	for _, item := range f.items {
		if item.Group == GroupRedacted && set.Leaves(item.Text, item.Rule, false) {
			leftIn = append(leftIn, item.Text)
		}
	}
	chosen := func(text string) bool {
		return redactor.Finds(text) || slices.ContainsFunc(leftIn, func(left string) bool { return strings.Contains(text, left) })
	}
	var with func(key string, recorded, ruled any) any
	with = func(key string, recorded, ruled any) any {
		switch r := recorded.(type) {
		case string:
			// What was redacted can be a text that the rules had been over.
			if after, ok := ruled.(string); chosen(r) || ok && redactor.Finds(after) {
				if one, ok := redactor.RedactJSON(map[string]any{key: r}).(map[string]any); ok {
					return one[key]
				}
			}
		case []any:
			if other, ok := ruled.([]any); ok && len(other) == len(r) {
				list := make([]any, len(r))
				for i := range r {
					list[i] = with(key, r[i], other[i])
				}
				return list
			}
		case map[string]any:
			if other, ok := ruled.(map[string]any); ok {
				object := make(map[string]any, len(other))
				for name, value := range other {
					object[name] = with(name, r[name], value)
				}
				return object
			}
		}
		return ruled
	}
	return with("", f.recorded, f.ruled)
}

// detailsWith returns what is sent beside the entries with the choices applied.
func (f *copyFacts) detailsWith(redactor *redactchoice.Redactor, set redactchoice.Set) (details schema.AuthoritativePublishRequest, err error) {
	raw, err := json.Marshal(f.details)
	if err != nil {
		return details, err
	}
	var document any
	if err := json.Unmarshal(raw, &document); err != nil {
		return details, err
	}
	if raw, err = json.Marshal(redactor.RedactJSON(document)); err != nil {
		return details, err
	}
	if err := json.Unmarshal(raw, &details); err != nil {
		return details, err
	}
	if details.Quality != nil && f.input.Quality != nil {
		input, quality := f.input, *f.input.Quality
		title := store.TitleWithout(set, input)
		quality.TitleGenerated, input.Quality, input.Choices = &title, &quality, set
		// A publish takes the redacted messages out before the files, so a title is
		// not made from one of them again.
		left := f.entries
		for _, entries := range []*[]schema.SessionEntry{&input.Entries, &left} {
			if *entries, err = set.RedactMessages(*entries); err != nil {
				return details, err
			}
		}
		title = push.TitleWithoutFiles(set, input, left)
		title = push.PublicationTitle(push.PublicationSource{Input: input, Redactor: f.engine})
		details.Quality.TitleGenerated = &title
	}
	return details, nil
}

func (s *Service) copyFacts(ctx context.Context, id ingest.SessionID, review store.SessionReview, active string, rules Rules, policyDigest string, keep loadedfiles.Keep) (*copyFacts, error) {
	fields, err := json.Marshal(rules.Fields.Resolve())
	if err != nil {
		return nil, err
	}
	key := factsKey{id, review.GenerationID, policyDigest, string(fields), active, keep}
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
	facts := newCopyFacts(slices.Clone(reviewed.Input.Entries), reviewed.Positions, engine)
	facts.setSaved(slices.Clone(reviewed.Recorded))
	facts.files, facts.contents = reviewed.Input.LoadedFiles, reviewed.LoadedFiles
	findingsPolicy, err := rules.Policy.Digest()
	if err != nil {
		return nil, err
	}
	redacted, err := s.redactedItems(ctx, id, facts, reviewed.Review.GenerationID, rules, findingsPolicy, engine)
	if err != nil {
		return nil, err
	}
	source := push.PublicationSource{
		Input: reviewed.Input, Detail: reviewed.Detail, Emit: defaults.PublishSchemaVersion, Fields: rules.Fields, Redactor: engine,
	}
	publication, err := push.BuildPublication(ctx, source)
	var tooLarge *push.TooLargeToPublishError
	withoutImages := errors.As(err, &tooLarge)
	if withoutImages {
		// It is read without its images, so the person can redact some of them
		// and publish the rest.
		source.Input.Choices = redactchoice.Set{AllImages: true}
		publication, err = push.BuildPublication(ctx, source)
	}
	if err != nil {
		return nil, err
	}
	session, err := privacycheck.Read(string(id), publication, s.opts.OwnerEmails)
	if err != nil {
		return nil, err
	}
	if withoutImages {
		session.Images = facts.imagesIn()
	}
	facts.input, facts.details = reviewed.Input, publication.Request
	facts.extras = map[int]string{}
	for _, entry := range publication.Request.Entries {
		if entry.Extra != nil {
			facts.extras[entry.EntryIndex] = *entry.Extra
		}
	}
	facts.input.Entries, facts.details.Entries = facts.saved, nil
	if err := facts.addTranscript(reviewed, rules, publication.Transcript); err != nil {
		return nil, err
	}
	facts.title, facts.attached = session.Title, session.AttachedImages
	facts.addFiles(string(id))
	facts.addImages(string(id), session)
	facts.items = append(facts.items, facts.findingsOf(string(id), session)...)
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

// imagesIn lists the images of the stored entries, for a session whose
// publication is too large to be read with them.
func (f *copyFacts) imagesIn() []sessionreview.Image {
	var images []sessionreview.Image
	at := map[redactchoice.ImageID]int{}
	for _, entry := range f.entries {
		for _, field := range store.AllEntryFields {
			_, found := sessionreview.TakeImages(field.Of(entry))
			for _, one := range found {
				id := redactchoice.ImageID(one.Digest)
				n, known := at[id]
				if !known {
					n, at[id] = len(images), len(images)
					image := sessionreview.Image{EncodedImage: one}
					if entry.ToolCallID != nil {
						image.ToolCallID = *entry.ToolCallID
					}
					if entry.ToolNamesCSV != nil {
						image.Tool = *entry.ToolNamesCSV
					}
					images = append(images, image)
				}
				images[n].Places = append(images[n].Places, sessionreview.Place{Part: sessionreview.PartTranscript, EntryIndex: entry.EntryIndex})
			}
		}
	}
	return images
}

// reviewedCopy reads the copy of a session that is under review.
func (s *Service) reviewedCopy(ctx context.Context, id ingest.SessionID) (*copyFacts, error) {
	review, err := s.db.SessionReview(ctx, id)
	if err != nil {
		return nil, err
	}
	rules, policyDigest, err := s.rules()
	if err != nil {
		return nil, err
	}
	changes, err := s.db.ReviewChanges(ctx, id)
	if err != nil {
		return nil, err
	}
	choices, err := s.db.RedactionChoices(ctx, id)
	if err != nil {
		return nil, err
	}
	keep := rules.Files.Keep(push.SavedFileChoices(choices.Set(s.db.RedactionKey())))
	return s.copyFacts(ctx, id, review, changes.Active, rules, policyDigest, keep)
}

// FileTexts returns the instruction and memory files that the agent loaded in the
// reviewed copy, whatever was chosen about them. sessionID is the session or the
// subagent session that loaded them.
func (s *Service) FileTexts(ctx context.Context, sessionID string) ([]FileText, error) {
	member, err := ingest.NewSessionID(sessionID)
	if err != nil {
		return nil, err
	}
	facts, err := s.reviewedCopy(ctx, member)
	if err != nil {
		return nil, err
	}
	texts := []FileText{}
	for _, content := range facts.contents {
		one := FileText{Group: GroupInstructions, Name: content.Name, Text: content.Text}
		if content.Kind == loadedfiles.Memory {
			one.Group = GroupMemory
		}
		if at := facts.place(content.Entry).Position; at != nil {
			one.Turn = &at.Turn
		}
		texts = append(texts, one)
	}
	return texts, nil
}

// ErrNoImage says that the reviewed copy has no such image.
var ErrNoImage = errors.New("this image is not in the session")

// ImageData returns an image of the copy under review, for the person's own
// page. sessionID is the session or the subagent session that holds it.
func (s *Service) ImageData(ctx context.Context, sessionID string, id redactchoice.ImageID) (data []byte, mediaType string, err error) {
	member, err := ingest.NewSessionID(sessionID)
	if err != nil {
		return nil, "", err
	}
	facts, err := s.reviewedCopy(ctx, member)
	if err != nil {
		return nil, "", err
	}
	for _, entry := range facts.entries {
		for _, field := range store.AllEntryFields {
			if data, mediaType, ok := sessionreview.ImageData(field.Of(entry), id); ok {
				return data, mediaType, nil
			}
		}
	}
	return nil, "", ErrNoImage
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

// loadedFiles lists the kinds of files the agent loaded, with what was chosen
// about each.
func (f *copyFacts) loadedFiles(saved, setting push.FileChoices) (kinds []LoadedFiles) {
	decided := func(choice config.LoadedFileChoice) *store.Decision {
		switch choice {
		case config.LoadedFileInclude:
			return decision(store.DecisionLeaveIn)
		case config.LoadedFileLeaveOut:
			return decision(store.DecisionRedact)
		}
		return nil
	}
	for _, kind := range []LoadedFiles{
		{Group: GroupInstructions, Choice: decided(saved.Instructions), Setting: decided(setting.Instructions)},
		{Group: GroupMemory, Choice: decided(saved.Memory), Setting: decided(setting.Memory)},
	} {
		is, _ := loadedKindOf(kind.Group)
		of := f.files.Only(is)
		if kind.Names, kind.Count = of.Names(), of.Count(is); kind.Count > 0 {
			kinds = append(kinds, kind)
		}
	}
	return kinds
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

func (f *copyFacts) findingsOf(session string, check privacycheck.Session) (items []Item) {
	for _, finding := range check.Findings {
		if finding.Advisory {
			continue
		}
		code := privacycheck.DecisionOf(finding)
		item := Item{
			SessionID: session, Group: groupOf(code), Kind: string(code), Rule: finding.Rule, Preview: finding.Preview,
			checked: true, live: true,
		}
		for _, text := range finding.Texts {
			if text = redactchoice.Matched(text); !slices.Contains(item.texts, text) {
				item.texts = append(item.texts, text)
			}
		}
		item.ID = itemID(session, item.Group, finding.Rule, hex.EncodeToString(finding.Value[:]))
		for _, place := range finding.Places {
			if place.EntryIndex >= 0 {
				item.foundIn = append(item.foundIn, place.EntryIndex)
				item.Places = append(item.Places, f.place(place.EntryIndex))
			}
		}
		if len(item.texts) > 0 {
			item.Text = item.texts[0]
		} else if item = f.wholeMessage(item, item.Places); len(item.texts) == 0 {
			continue // it is about no text and no message, so nothing can be chosen
		}
		if at := sameFinding(items, item); at >= 0 {
			items[at].addFinding(item)
			continue
		}
		items = append(items, item)
	}
	return items
}

// sameFinding returns the item that asks about the same thing as another one.
// The check tells two values apart by what is around them, and a person sees the
// same text twice.
func sameFinding(items []Item, item Item) int {
	return slices.IndexFunc(items, func(known Item) bool {
		shared := func(text string) bool { return slices.Contains(known.texts, text) }
		return known.ID == item.ID || known.checked && known.Rule == item.Rule && slices.ContainsFunc(item.texts, shared)
	})
}

// addFinding adds the places of a finding that asks about the same thing.
func (i *Item) addFinding(other Item) {
	i.live, i.Places, i.foundIn = true, slices.Clone(i.Places), slices.Concat(i.foundIn, other.foundIn)
	for _, place := range other.Places {
		if !slices.ContainsFunc(i.Places, func(p Place) bool { return p.EntryIndex == place.EntryIndex }) {
			i.Places = append(i.Places, place)
		}
	}
	i.texts = slices.Compact(slices.Sorted(slices.Values(slices.Concat(i.texts, other.texts))))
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
	entries := facts.saved
	redacted, err := recorder.RedactEntries(entries, stored)
	var tooLarge *push.TooLargeToPublishError
	withoutImages := errors.As(err, &tooLarge)
	if withoutImages {
		// The rules read it without its images. These results have other offsets
		// than the stored text, so they are not stored.
		if entries, err = push.WithoutImages(engine, entries); err == nil {
			redacted, err = recorder.RedactEntries(entries, nil)
		}
	}
	if err != nil {
		return nil, err
	}
	if redacted.Scanned > 0 && !withoutImages {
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
	byIndex := make(map[int]schema.SessionEntry, len(entries))
	for _, entry := range entries {
		byIndex[entry.EntryIndex] = entry
	}
	type value struct{ rule, text string }
	index := map[value]int{}
	var items []Item
	for _, record := range redacted.Records {
		entry := byIndex[record.EntryIndex]
		for _, field := range store.AllEntryFields {
			source := field.Of(entry)
			list := record.FindingsOf(string(field))
			if record.Uncovered {
				// What the rules do to the entry cannot be written as findings, for
				// example because of its extra document. Its texts are read again.
				end := 0
				for _, match := range engine.Detect(source) {
					if match.Offset >= end {
						end = match.Offset + match.Length
						list = append(list, findings.Finding{Span: findings.Span{Offset: match.Offset, Length: match.Length}, Rule: match.Rule, Category: match.Category})
					}
				}
			}
			for _, finding := range list {
				if finding.Offset+finding.Length > len(source) {
					return nil, fmt.Errorf("list what the rules redact in session %s: a stored finding is outside its text; run `peasant harvest index --force` to read the session again", id)
				}
				match := source[finding.Offset : finding.Offset+finding.Length]
				text := redactchoice.Matched(match)
				if !redactchoice.Holds(field.Of(facts.entry(record.EntryIndex)), text) {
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
						Replacement: engine.Redact(match, []redact.Match{{Rule: finding.Rule, Category: finding.Category, Offset: 0, Length: len(match), MatchedText: match}}),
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
func (f *copyFacts) itemsWith(session string, found []Item, set redactchoice.Set, suggestions []store.RedactionSuggestion, always func(text string) bool) ([]Item, error) {
	states, err := f.statesWith(set, always)
	if err != nil {
		return nil, err
	}
	// shown holds the names of the texts that are an item.
	shown := map[findings.Digest]bool{}
	items := make([]Item, 0, len(found)+len(suggestions))
	add := func(item Item) {
		for _, text := range item.texts {
			shown[set.Key.Name(text)] = true
		}
		items = append(items, item)
	}
	for _, item := range found {
		var is bool
		if item.Decision, is = states.of(item); !is || item.added && states.insideLeftIn(item) {
			continue // it is not there, or it is the same question again
		}
		if item.Group != GroupRedacted && item.Decision != nil && *item.Decision == store.DecisionRedact && len(item.texts) > 0 &&
			!slices.ContainsFunc(item.texts, func(text string) bool { return !set.IsSecret(text) || set.Redacts(text, false) }) {
			continue // it is redacted as a secret, and addSecrets shows that
		}
		item.Always = always(item.Text)
		if item.Decision == nil && !item.live && item.Image == nil && item.Group != GroupRedacted {
			// The message it was found in is redacted. What is left to ask about is
			// where it still stands.
			if places := states.seen(item.texts); len(places) > 0 {
				item.Places = places
			}
		}
		if item.Decision == nil && !item.turn && len(item.texts) > 1 {
			// It was found in more than one form. The one to show is one that is sent.
			if at := slices.IndexFunc(item.texts, func(text string) bool { return len(states.seen([]string{text})) > 0 }); at >= 0 {
				item.Text = item.texts[at]
			}
		}
		add(item)
	}
	items = f.addSecrets(session, items, states)
	// Some rules know a value by its name, such as what stands after "password".
	// The same value elsewhere is a question of its own when it can be ordinary
	// text.
	for _, item := range slices.Clone(items) {
		if item.Group != GroupRedacted || item.Decision != nil || item.secret {
			continue
		}
		texts := [][]string{item.texts}
		if item.Kind == string(privacycheck.HiddenKeys) {
			texts = nil
			for _, value := range redactchoice.SecretValues(item.Rule, item.Text) {
				texts = append(texts, []string{value})
			}
		}
		for _, texts := range texts {
			if slices.ContainsFunc(texts, func(text string) bool { return set.IsSecret(text) || set.IsLeftSecret(text) }) {
				continue
			}
			if slices.ContainsFunc(items, func(other Item) bool {
				return other.Group != GroupRedacted && slices.ContainsFunc(texts, func(text string) bool { return slices.Contains(other.texts, text) })
			}) {
				continue
			}
			places := states.seen(texts)
			if len(places) == 0 {
				continue
			}
			seen := Item{
				ID: itemID(session, GroupOther, "seen", item.Rule, texts[0]), SessionID: session, Group: groupOfHidden(item.Kind), Kind: item.Kind,
				Text: texts[0], texts: texts, Places: places, Always: always(texts[0]),
			}
			seen.Decision, _ = states.of(seen)
			add(seen)
		}
	}
	// A short secret is redacted without asking only where it stands alone.
	for _, secret := range set.Secrets {
		text := set.Key.First(secret, f.texts)
		if text == "" || !secret.IsShort() || set.Redacts(text, false) {
			continue
		}
		if places := states.seenInside(text); len(places) > 0 {
			inside := Item{
				ID: itemID(session, GroupPasswords, "inside", text), SessionID: session, Group: GroupPasswords, Kind: string(privacycheck.HiddenKeys),
				Rule: redactchoice.InsideWord, Text: text, texts: []string{text}, Places: places, Always: always(text),
			}
			if set.Leaves(text, redactchoice.InsideWord, false) {
				inside.Decision = decision(store.DecisionLeaveIn)
			}
			add(inside)
		}
	}
	for _, suggestion := range suggestions {
		item := Item{
			ID: itemID(session, GroupSuggestions, fmt.Sprint(suggestion.ID)), SessionID: session, Group: GroupSuggestions,
			Kind: string(suggestion.Kind), Reason: suggestion.Reason, Agent: suggestion.Agent,
		}
		switch suggestion.Kind {
		case store.SuggestText:
			item.Text, item.texts = suggestion.Text, []string{suggestion.Text}
			item.Places, item.Always = f.placesOf(suggestion.Text), always(suggestion.Text)
		case store.SuggestTurn:
			item = f.wholeMessage(item, []Place{f.place(suggestion.EntryIndex)})
		case store.SuggestImage:
			item.Image = &Image{ID: suggestion.Image}
			for _, known := range f.items {
				if known.Image != nil && known.Image.ID == suggestion.Image {
					item.Image, item.Places = known.Image, known.Places
				}
			}
		}
		item.Decision, _ = states.of(item)
		add(item)
	}
	// What the person redacted without being asked. A message is shown whole, and
	// then its texts are not shown again.
	own := Item{SessionID: session, Group: GroupAdded, Decision: decision(store.DecisionRedact), Replacement: redactchoice.TextPlaceholder}
	for _, entry := range f.entries {
		texts := redactchoice.TextsOf(entry)
		if len(texts) == 0 || slices.ContainsFunc(texts, func(text string) bool { return !set.Redacts(text, true) }) || f.under(entry, set) {
			continue
		}
		if !slices.ContainsFunc(texts, func(text string) bool { return !shown[set.Key.Name(text)] }) {
			continue
		}
		item := f.wholeMessage(own, []Place{f.place(entry.EntryIndex)})
		item.ID, item.Kind = itemID(session, GroupAdded, "turn", fmt.Sprint(entry.EntryIndex)), string(store.SuggestTurn)
		add(item)
	}
	for _, redacted := range set.Redact {
		text := set.Key.First(redacted, f.texts)
		if text == "" || shown[redacted.Name] {
			continue
		}
		item := own
		item.ID, item.Kind = itemID(session, GroupAdded, "text", text), string(store.ChoiceText)
		item.Text, item.texts, item.turn, item.Places, item.Always = text, []string{text}, redacted.Whole, f.placesOf(text), always(text)
		add(item)
	}
	slices.SortStableFunc(items, func(a, b Item) int {
		return cmp.Compare(slices.Index(AllGroups, a.Group), slices.Index(AllGroups, b.Group))
	})
	states.addSpots(items)
	return items, nil
}

// placeTexts returns the texts of an item that have single places.
func (i Item) placeTexts() []string {
	if i.turn || i.Image != nil || i.holds() {
		return nil
	}
	return i.texts
}

// addSpots sets the single places of the items, in the order of the transcript.
func (s itemStates) addSpots(items []Item) {
	var texts []string
	for _, item := range items {
		texts = append(texts, item.placeTexts()...)
	}
	all := s.facts.ruledPlaces(s.redactor, texts)
	words := map[int]func(redactchoice.TextPlace) (before, after string){}
	for i := range items {
		item := &items[i]
		for _, text := range item.placeTexts() {
			found := all[text]
			first, last := 0, 0 // the places in one string
			same, all := map[redactchoice.Anchor]int{}, map[redactchoice.Anchor]int{}
			for _, place := range found.Places {
				all[place.Anchor]++
			}
			for n, place := range found.Places {
				in := s.facts.texts[place.String]
				if n == last {
					for first = n; last < len(found.Places) && found.Places[last].String == place.String; {
						last++
					}
				}
				spot := Spot{
					ID:    itemID(item.SessionID, "", "place", text, hex.EncodeToString(place.Anchor[:]), fmt.Sprint(same[place.Anchor], all[place.Anchor])),
					Place: s.facts.place(s.facts.textOf[place.String]), ByRule: found.ByRule[n], Text: text, anchor: place.Anchor,
				}
				same[place.Anchor]++
				spot.Likely = spot.ByRule || slices.Contains(item.foundIn, spot.EntryIndex)
				spot.Redacted, spot.LeftIn = s.read(in).At(s.set.Key, in, text, found.Places[first:last], n-first)
				if words[place.String] == nil {
					words[place.String] = redactchoice.Around(in)
				}
				spot.Before, spot.After = words[place.String](place)
				item.Spots = append(item.Spots, spot)
			}
		}
		slices.SortStableFunc(item.Spots, func(a, b Spot) int { return cmp.Compare(a.EntryIndex, b.EntryIndex) })
	}
}

// ruledPlaces returns the places of texts in the copy. They do not depend on what
// the person chose, so they are kept.
func (f *copyFacts) ruledPlaces(redactor *redactchoice.Redactor, texts []string) map[string]redactchoice.RuledPlaces {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ruledAt == nil {
		f.ruledAt = map[string]redactchoice.RuledPlaces{}
	}
	var unknown []string
	for _, text := range texts {
		if _, known := f.ruledAt[text]; !known && !slices.Contains(unknown, text) {
			unknown = append(unknown, text)
		}
	}
	if len(unknown) > 0 {
		for i, places := range redactor.RuledPlaces(unknown, f.texts, f.before) {
			f.ruledAt[unknown[i]] = places
		}
	}
	return maps.Clone(f.ruledAt)
}

// addSecrets shows where the secrets of the transcript stand apart from where a
// rule redacts them. The item of the rule gets those places too.
func (f *copyFacts) addSecrets(session string, items []Item, states itemStates) []Item {
	for _, secret := range slices.Concat(states.set.Secrets, states.set.LeftSecrets) {
		text := states.set.Key.First(secret, f.texts)
		if text == "" {
			continue
		}
		places := f.placesBesideRules(states.set.Key, secret, text)
		left := states.set.IsLeftSecret(text)
		at := slices.IndexFunc(items, func(item Item) bool {
			is := slices.ContainsFunc(item.texts, func(one string) bool { return states.set.Key.Name(one) == secret.Name })
			return is && !item.turn && item.Group == GroupRedacted && (!left || item.Decision != nil)
		})
		switch {
		case at >= 0:
			item := &items[at]
			item.secret, item.Places = true, slices.Clone(item.Places)
			for _, place := range places {
				if !slices.ContainsFunc(item.Places, func(known Place) bool { return known.EntryIndex == place.EntryIndex }) {
					item.Places = append(item.Places, place)
				}
			}
			slices.SortFunc(item.Places, func(a, b Place) int { return a.EntryIndex - b.EntryIndex })
			if item.Decision == nil {
				item.Decision, _ = states.of(*item)
			}
		case len(places) > 0:
			item := Item{
				ID: itemID(session, GroupRedacted, "secret", text), SessionID: session, Group: GroupRedacted, Kind: string(privacycheck.HiddenKeys),
				Text: text, texts: []string{text}, Places: places, Replacement: redactchoice.TextPlaceholder, Always: states.always(text), secret: true,
			}
			if item.Decision, _ = states.of(item); item.Decision == nil && left && states.sees(item) {
				item.Decision = decision(store.DecisionLeaveIn)
			}
			items = append(items, item)
		}
	}
	return items
}

// placesBesideRules returns the places where a secret stands and the rules leave
// it.
func (f *copyFacts) placesBesideRules(key redactchoice.Key, secret redactchoice.Text, text string) (places []Place) {
	rules, err := redactchoice.NewRedactor(f.engine, redactchoice.Set{})
	if err != nil {
		return nil
	}
	for _, place := range f.placesOf(text) {
		if slices.ContainsFunc(redactchoice.TextsOf(f.entry(place.EntryIndex)), func(where string) bool {
			return key.HoldsSecret(where, secret) && key.HoldsSecret(rules.ApplyRules(where), secret)
		}) {
			places = append(places, place)
		}
	}
	return places
}

// itemStates says what became of an item. It is what readers see of it, and not
// what was chosen: a passage around it can be redacted, or a pattern of the
// person can win over their choice to leave it in.
type itemStates struct {
	facts  *copyFacts
	set    redactchoice.Set
	always func(text string) bool
	read   func(text string) redactchoice.Reading
	// messages are the entries without what belongs to those redacted whole.
	messages []schema.SessionEntry
	// redactor is the one of a publish.
	redactor *redactchoice.Redactor
}

func (f *copyFacts) statesWith(set redactchoice.Set, always func(text string) bool) (itemStates, error) {
	if always == nil {
		always = func(string) bool { return false }
	}
	redactor, err := redactchoice.NewRedactor(f.engine, set)
	if err != nil {
		return itemStates{}, err
	}
	messages, err := set.RedactMessages(f.entries)
	if err != nil {
		return itemStates{}, err
	}
	return itemStates{facts: f, set: set, always: always, read: f.readWith(redactor, set), messages: messages, redactor: redactor}, nil
}

// of returns the state of an item, which is nil while the person has not
// decided. It returns false for something that is not in the session with the
// choices applied.
func (s itemStates) of(item Item) (*store.Decision, bool) {
	redacted, leftIn := decision(store.DecisionRedact), decision(store.DecisionLeaveIn)
	if item.Image != nil {
		switch id := item.Image.ID; {
		case slices.Contains(s.set.Images, id) || s.set.AllImages && !slices.Contains(s.set.KeepImages, id):
			return redacted, true
		case slices.Contains(s.set.KeepImages, id):
			return leftIn, true
		}
		return nil, true
	}
	texts := item.texts
	if len(texts) == 0 {
		return nil, true
	}
	sight, gone := redactchoice.NotThere, false
	for _, text := range texts {
		in := []string{text}
		if !item.turn {
			in = nil
			for _, place := range item.Places {
				in = append(in, redactchoice.TextsOf(s.facts.entry(place.EntryIndex))...)
			}
		}
		for _, where := range in {
			reading := s.read(where)
			sight = max(sight, reading.Of(text))
			gone = gone || reading.Of(where) == redactchoice.Hidden
		}
	}
	every := func(is func(text string) bool) bool {
		return !slices.ContainsFunc(texts, func(text string) bool { return !is(text) })
	}
	// The check reads what is sent, and finds a text again in a single place where
	// the person left it in.
	visible := item.live && !s.insidePlace(item) || sight == redactchoice.Seen
	leaves := func(text string) bool { return s.set.Leaves(text, item.rule(), item.turn) }
	chosen := every(func(text string) bool { return s.always(text) || s.set.Redacts(text, item.turn) })
	switch {
	case visible && (s.insideLeftIn(item) || every(leaves)), visible && item.secret && s.insidePassage(item),
		// A rule redacts a part of a suggestion that the person turned down.
		sight == redactchoice.InPart && item.Rule == "" && every(leaves):
		return leftIn, true
	case item.Group == GroupRedacted && !chosen:
		return nil, true // the rules redact it, and itemsWith asks about where they do not
	case visible:
		return nil, true
	case !chosen && item.Group != GroupRedacted && (sight == redactchoice.InPart || sight == redactchoice.NotThere && !gone):
		// Another choice changed it. If the check finds something in the rest, that
		// is an item of its own.
		return nil, false
	case !chosen && (len(s.seen(texts)) > 0 || s.inTitle(texts)):
		// The message it is in is redacted, and the text stands in another one,
		// where the check does not know it for what it is.
		return nil, true
	}
	return redacted, true
}

// seen returns the places where readers see one of the texts, apart from what the
// person left in.
func (s itemStates) seen(texts []string) (places []Place) {
	for _, text := range texts {
		for _, place := range s.facts.placesOf(text) {
			if slices.Contains(places, place) {
				continue
			}
			if slices.ContainsFunc(redactchoice.TextsOf(s.facts.entry(place.EntryIndex)), func(where string) bool {
				reading := s.read(where)
				return reading.Of(text) == redactchoice.Seen && !reading.InsideLeftIn(text)
			}) {
				places = append(places, place)
			}
		}
	}
	return places
}

// seenInside returns the places where readers see a short secret inside longer
// words. What an agent program recorded beside a message counts too.
func (s itemStates) seenInside(text string) []Place {
	places := s.seen([]string{text})
	for _, entry := range s.messages {
		if entry.Extra == nil || !redactchoice.Holds(*entry.Extra, text) || slices.ContainsFunc(places, func(place Place) bool { return place.EntryIndex == entry.EntryIndex }) {
			continue
		}
		if redactchoice.Holds(s.redactor.Extra(*entry.Extra), text) {
			places = append(places, s.facts.place(entry.EntryIndex))
		}
	}
	slices.SortFunc(places, func(a, b Place) int { return a.EntryIndex - b.EntryIndex })
	return places
}

// sees reports whether readers see the text of an item at one of its places.
func (s itemStates) sees(item Item) bool {
	return slices.ContainsFunc(item.Places, func(place Place) bool {
		return slices.ContainsFunc(redactchoice.TextsOf(s.facts.entry(place.EntryIndex)), func(where string) bool {
			return s.read(where).Of(item.Text) == redactchoice.Seen
		})
	})
}

func (s itemStates) inTitle(texts []string) bool {
	return slices.ContainsFunc(texts, func(text string) bool { return redactchoice.Holds(s.facts.sentTitle(), text) })
}

// insidePassage reports whether a secret stands in a passage that the person left
// in.
func (s itemStates) insidePassage(item Item) bool {
	return slices.ContainsFunc(item.Places, func(place Place) bool {
		return slices.ContainsFunc(redactchoice.TextsOf(s.facts.entry(place.EntryIndex)), func(where string) bool { return s.read(where).InsidePassage(item.Text) })
	})
}

// insidePlace reports whether each text of an item is, or is inside, a single
// place that the person left in.
func (s itemStates) insidePlace(item Item) bool {
	return len(s.set.Places) > 0 && len(item.texts) > 0 && !slices.ContainsFunc(item.texts, func(text string) bool {
		return !slices.ContainsFunc(item.Places, func(place Place) bool {
			return slices.ContainsFunc(redactchoice.TextsOf(s.facts.entry(place.EntryIndex)), func(where string) bool { return s.read(where).InsidePlace(text) })
		})
	})
}

// insideLeftIn reports whether each text of an item is, or is inside, something
// that a rule would redact and that the person left in.
func (s itemStates) insideLeftIn(item Item) bool {
	inside := func(text string) bool {
		return slices.ContainsFunc(item.Places, func(place Place) bool {
			return slices.ContainsFunc(redactchoice.TextsOf(s.facts.entry(place.EntryIndex)), func(where string) bool { return s.read(where).InsideLeftIn(text) })
		})
	}
	return len(item.texts) > 0 && !slices.ContainsFunc(item.texts, func(text string) bool { return !inside(text) })
}

// wholeMessage makes an item about the entries at the places and what belongs
// to them.
func (f *copyFacts) wholeMessage(item Item, places []Place) Item {
	item.turn, item.Places = true, places
	for _, entry := range f.entries {
		if slices.ContainsFunc(places, func(p Place) bool { return f.belongs(entry, p.EntryIndex) }) {
			item.texts = append(item.texts, redactchoice.TextsOf(entry)...)
		}
	}
	if len(item.texts) > 0 {
		item.Text = item.texts[0]
	}
	return item
}

// belongs reports whether an entry is the one at index, or a tool call or a
// result under it.
func (f *copyFacts) belongs(entry schema.SessionEntry, index int) bool {
	for range f.entries {
		if entry.EntryIndex == index {
			return true
		}
		if entry.ParentIndex == nil {
			return false
		}
		entry = f.entry(*entry.ParentIndex)
	}
	return false
}

// under reports whether the message an entry belongs to is redacted whole.
func (f *copyFacts) under(entry schema.SessionEntry, set redactchoice.Set) bool {
	if entry.ParentIndex == nil {
		return false
	}
	texts := redactchoice.TextsOf(f.entry(*entry.ParentIndex))
	return len(texts) > 0 && !slices.ContainsFunc(texts, func(text string) bool { return !set.Redacts(text, true) })
}

func (f *copyFacts) entry(index int) schema.SessionEntry {
	if index >= 0 && index < len(f.entries) && f.entries[index].EntryIndex == index {
		return f.entries[index]
	}
	for _, entry := range f.entries {
		if entry.EntryIndex == index {
			return entry
		}
	}
	return schema.SessionEntry{EntryIndex: -1}
}

func decision(d store.Decision) *store.Decision { return &d }

func (f *copyFacts) placesOf(text string) []Place {
	f.mu.Lock()
	places, known := f.holding[text]
	f.mu.Unlock()
	if known {
		return places
	}
	for _, entry := range f.entries {
		if slices.ContainsFunc(store.AllEntryFields, func(field store.EntryField) bool {
			return redactchoice.Holds(field.Of(entry), text)
		}) {
			places = append(places, f.place(entry.EntryIndex))
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.holding == nil {
		f.holding = map[string][]Place{}
	}
	f.holding[text] = places
	return places
}
