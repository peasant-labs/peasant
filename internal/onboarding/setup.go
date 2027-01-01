package onboarding

import (
	"time"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/redact"
)

// The words setup says outside its fields. The browser and the terminal show the
// same sentences, so both read them here.
const (
	// SetupWelcomeTitle is the heading of the page before the first step.
	SetupWelcomeTitle = "welcome to peasant"
	// SetupWelcomeLead says how long setup is.
	SetupWelcomeLead = "set up peasant in three short steps."
	// SetupWelcomeLocal is the promise the first page makes.
	SetupWelcomeLocal = "this is entirely local, and nothing gets sent over the network unless you opt in to it."
	// SetupNoSessionsTitle and SetupNoSessionsBody are said when a finished scan
	// found nothing to import.
	SetupNoSessionsTitle = "didn't find any sessions"
	SetupNoSessionsBody  = "scan again once you've used any of these harnesses."
	// SetupLeftOut stands under the list of first sessions. A save excludes what
	// was listed and not chosen, and the settings open the same list again.
	SetupLeftOut = "what you leave out stays out. choose it any time in settings."
	// SetupOwnPatterns is said under redaction in the terminal. It names the
	// browser because the terminal's own settings do not show the patterns.
	SetupOwnPatterns = "you can add your own custom patterns in the browser settings."
	// SetupLogInSlow is said once a login has waited for SetupLogInSlowAfter: a
	// login that ends on a page of the browser is not always reported back.
	SetupLogInSlow = "if your browser says the login failed, stop waiting and try again."
)

// SetupLogInSlowAfter is how long a login waits before SetupLogInSlow is said.
const SetupLogInSlowAfter = 30 * time.Second

// SetupActionLocal and SetupActionOnline are the two answers of the first step.
// They are the tokens the connection question has always had: skip and accept.
const (
	SetupActionLocal  = "skip"
	SetupActionOnline = "accept"
)

// BuildSetupModel returns the three steps of setup: usage, import & privacy,
// and review & save. Saving comes before choosing sessions, so
// there is no selection stop and no ingest stop: the sessions are chosen after
// the save, in a model of ScopeSelection, and that save starts the import.
//
// The fields are the ones BuildModel(ScopeFull) binds, with setup's own words.
// Publication, auto-publish, license and sharing are not asked here. They stay
// in the full section list, which the settings page and the terminal's guided
// sections read, and a save of this model never writes them.
func BuildSetupModel() Model {
	model, err := ModelFromStops(ScopeFull, setupStops(), nil)
	if err != nil {
		panic(err)
	}
	return model
}

func setupStops() []Stop {
	return []Stop{
		{
			Key:   FlowVillage,
			Title: "usage",
			Phase: &Phase{},
			Fields: []Field{
				Action(FieldVillage, "usage", "",
					ActionOption{Token: SetupActionLocal, Label: "local", Description: "everything stays on this computer."},
					ActionOption{Token: SetupActionOnline, Label: "online", Description: "log in to peasant online to share your sessions with others."}),
			},
		},
		{
			Key:    FlowImportPrivacy,
			Title:  "import & privacy",
			Fields: []Field{setupBranchesField(), setupRetentionField(), setupRedactionField()},
		},
		{
			Key:    FlowReview,
			Title:  "review & save",
			Phase:  &Phase{},
			Fields: []Field{Notice(FieldReview, "review & save", "nothing is saved until you save here.")},
		},
	}
}

// setupBranchesField names both positions of the switch, so a review can say
// what the switch does and not only that it is on.
func setupBranchesField() Field {
	field := Toggle(FieldAutoIngest, "new Git branches", "when you start working on a new branch of a project you chose, its sessions are imported too. turn this off to pick new branches yourself.", autoIngestLens()).(*field)
	field.options = []Option{
		{Value: "true", Label: "import automatically"},
		{Value: "false", Label: "leave out"},
	}
	return field
}

func setupRetentionField() Field {
	field := IntChoice(FieldRetention, "claude code sessions", "claude code deletes them after 30 days by default.", retentionLens(),
		[]EnumOption[int]{
			{Label: "30 days", Value: 30},
			{Label: "90 days", Value: 90},
			{Label: "1 year", Value: 365},
			{Label: "don't delete", Value: NeverExpireDays},
		}).(*field)
	field.destination = DestClaudeSettings
	field.conditions = []Condition{{Kind: CondClaudeSessionsPossible}}
	return field
}

func setupRedactionField() Field {
	options := make([]EnumOption[redact.RedactionLevel], 0, len(config.OfferedRedactionLevels))
	for _, level := range config.OfferedRedactionLevels {
		options = append(options, EnumOption[redact.RedactionLevel]{Label: level.String(), Value: level})
	}
	field := newChoice(FieldPrivacy, "redaction", "redacts keys and passwords, emails and phone numbers, and your username in file paths. people's names, project names and git links stay.", redactionLens(), options)
	field.example = setupRedactionExample
	return field
}

// setupRedactionExample is one address before and after. The after line is what
// the redactor answers now, never a string written here.
func setupRedactionExample(WriteContext) ([]ExampleLine, error) {
	return redactionSampleLines(redact.Standard, "wren@example.com", redact.CategoryPII)
}
