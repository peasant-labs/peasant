package setup

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/schema"
)

// commitLockWait bounds how long a save waits for another program's save.
const commitLockWait = 5 * time.Second

// Source is what setup reads from this computer and writes to it. Every field
// is a boundary the command supplies, so a test runs setup over a temporary
// folder.
type Source struct {
	// ConfigPath is the configuration file both saves write.
	ConfigPath string
	// Load reads the configuration, or the defaults when there is no file.
	Load func() (*config.Config, error)
	// RetentionNow is the period Claude Code already deletes its sessions
	// after. The bool is false when it has none of its own.
	RetentionNow func() (int, bool)
	// Retention writes Claude Code's period.
	Retention onboarding.RetentionWriter
	// ClaudeInstalled reports whether Claude Code keeps a folder here.
	ClaudeInstalled func() bool
	// Stored lists the sessions the local store already holds.
	Stored func(ctx context.Context) ([]store.IngestedSessionRow, error)
	// Paths and Repositories resolve a session's folder to its project.
	Paths        ingest.PathIdentityResolver
	Repositories ingest.RepositoryIdentityResolver
}

// answers is what the person chose in the three steps, over the model the
// browser's setup uses. It decides nothing itself: visibility, comparison and
// saving belong to onboarding.
type answers struct {
	source      Source
	draft       *onboarding.Draft
	model       onboarding.Model
	given       onboarding.Answers
	resolutions onboarding.Resolutions

	installed bool
	connected bool
	scan      onboarding.ScanState
	claude    bool
}

// openAnswers reads the configuration as it is now and starts with nothing
// answered.
func openAnswers(source Source) (*answers, error) {
	loaded, err := source.Load()
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", source.ConfigPath, err)
	}
	draft, err := onboarding.OpenDraft(source.ConfigPath, loaded)
	if err != nil {
		return nil, err
	}
	days := onboarding.RecommendedRetentionDays
	if now, ok := source.RetentionNow(); ok && now > 0 {
		days = now
	}
	if err := draft.SeedTransient(func(cfg *config.Config) { cfg.ClaudeRetentionDays = days }); err != nil {
		return nil, err
	}
	return &answers{
		source: source, draft: draft, model: onboarding.BuildSetupModel(),
		given: onboarding.Answers{}, resolutions: onboarding.Resolutions{},
		installed: source.ClaudeInstalled(),
	}, nil
}

func (a *answers) context() onboarding.WriteContext {
	return onboarding.WriteContext{
		Config:           a.draft.Working(),
		Answers:          a.given,
		VillageConnected: a.connected,
		LoginAvailable:   true,
		ClaudeSessions:   a.claude,
		ClaudeInstalled:  a.installed,
		ScanState:        a.scan,
	}
}

// fields are the settings a step shows now.
func (a *answers) fields(step onboarding.FlowKey) []onboarding.Field {
	stop, ok := a.model.StopByKey(step)
	if !ok {
		return nil
	}
	var shown []onboarding.Field
	for _, field := range stop.Fields {
		if onboarding.Visible(field, a.context()) {
			shown = append(shown, field)
		}
	}
	return shown
}

// setting is one field as a step draws it: every choice and the one in force.
type setting struct {
	field   onboarding.Field
	options []onboarding.Option
	current int
}

// value is the label of the choice in force.
func (s setting) value() string {
	return s.options[s.current].Label
}

// changeable reports whether there is anything to choose.
func (s setting) changeable() bool { return len(s.options) > 1 }

func (a *answers) setting(field onboarding.Field) (setting, error) {
	was, err := field.Read(a.draft.Working())
	if err != nil {
		return setting{}, err
	}
	options := field.Options()
	if field.Key() == onboarding.FieldRetention {
		if options, was, err = retentionOptions(options, was); err != nil {
			return setting{}, err
		}
	}
	value, answered := a.given[field.Key()]
	if !answered {
		value = was
	}
	for i, option := range options {
		if onboarding.SameSettingValue(value, optionValue(option, was)) {
			return setting{field: field, options: options, current: i}, nil
		}
	}
	return setting{}, fmt.Errorf("the saved value %s is not one setup can show for %q", value, field.Label())
}

// retentionOptions adds the period in force when it is not one setup offers,
// such as 45 days, so opening setup never changes it. Every period that means
// "never" reads as the one offered.
func retentionOptions(options []onboarding.Option, was schema.LocalSettingValue) ([]onboarding.Option, schema.LocalSettingValue, error) {
	days, err := onboarding.IntToken(was)
	if err != nil {
		return nil, nil, err
	}
	if onboarding.NeverExpires(days) {
		return options, onboarding.IntValue(onboarding.NeverExpireDays), nil
	}
	own := onboarding.Option{Value: strconv.Itoa(days), Label: fmt.Sprintf("%d days", days)}
	for _, option := range options {
		if option.Value == own.Value {
			return options, was, nil
		}
	}
	return append([]onboarding.Option{own}, options...), was, nil
}

// optionValue writes an option the way like is written: a quoted string for a
// token, a bare word for a number or a switch.
func optionValue(option onboarding.Option, like schema.LocalSettingValue) schema.LocalSettingValue {
	var text string
	if json.Unmarshal(like, &text) == nil {
		return onboarding.StringValue(option.Value)
	}
	return schema.LocalSettingValue(option.Value)
}

// change moves a setting to its next choice, and from the last to the first.
func (a *answers) change(key onboarding.FieldKey) error {
	field, ok := a.model.Field(key)
	if !ok {
		return fmt.Errorf("setup has no setting %q", key)
	}
	now, err := a.setting(field)
	if err != nil || !now.changeable() {
		return err
	}
	like, err := field.Read(a.draft.Working())
	if err != nil {
		return err
	}
	next := optionValue(now.options[(now.current+1)%len(now.options)], like)
	delete(a.resolutions, key)
	if len(now.options) > len(field.Options()) && onboarding.SameSettingValue(next, like) {
		// Back on a period of the person's own: that is no change, and the field
		// accepts only the choices it offers.
		delete(a.given, key)
		return nil
	}
	a.given[key] = next
	return nil
}

// changesClaude reports whether a save sets Claude Code's own period to another
// one than it has now.
func (a *answers) changesClaude() bool {
	value, answered := a.given[onboarding.FieldRetention]
	if !answered {
		now, ok := a.source.RetentionNow()
		return !ok || now <= 0
	}
	days, err := onboarding.IntToken(value)
	now, ok := a.source.RetentionNow()
	return err == nil && (!ok || now != days)
}

// savedNote is what a save has to say besides that it worked.
type savedNote string

// errConfigMoved is returned when another program changed a setting this save
// writes. Nothing was written. Saving again keeps the person's own choice.
var errConfigMoved = fmt.Errorf("config.yaml changed while setup was open, so nothing was saved. save again to keep what you chose here")

// save writes the answers. Settings the person did not touch are not written,
// except Claude Code's period: it was on the screen, so saving accepts it. shown
// is the context the review was drawn from.
func (a *answers) save(ctx context.Context, shown onboarding.WriteContext) (savedNote, error) {
	result, err := a.draft.Commit(ctx, onboarding.CommitInput{
		Model: a.model, Answers: a.given, Resolutions: a.resolutions, Context: shown,
		LockDeadline: time.Now().Add(commitLockWait),
		Hooks:        onboarding.CommitHooks{Retention: a.source.Retention, Publish: func(*config.Config) {}},
	})
	if err != nil {
		return "", err
	}
	return committed(result, a.resolutions)
}

// committed reads a commit's result. A conflict is settled in the person's
// favour for the next save, because the screen then says what happened.
func committed(result onboarding.CommitResult, resolutions onboarding.Resolutions) (savedNote, error) {
	if !result.Saved {
		for _, row := range result.Conflicts {
			key, err := onboarding.NewFieldKey(row.Field)
			if err != nil {
				return "", err
			}
			resolutions[key] = onboarding.Resolution{Choice: schema.LocalKickstartResolutionMine, Seen: row.Theirs}
		}
		return "", errConfigMoved
	}
	if result.Retention.Status == onboarding.RetentionFailed {
		return savedNote(result.Retention.Note), nil
	}
	return "", nil
}
