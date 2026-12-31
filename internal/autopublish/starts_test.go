package autopublish_test

import (
	_ "embed"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/autopublish"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/rule-starts.yaml
var ruleStartsYAML []byte

//go:embed testdata/hook-decisions.yaml
var hookDecisionsYAML []byte

// ruleStart is the start a case expects of a rule.
type ruleStart string

const (
	ruleStartKept   ruleStart = "kept"
	ruleStartNow    ruleStart = "now"
	ruleStartAbsent ruleStart = "none"
)

type ruleStartCase struct {
	Name string            `yaml:"name"`
	File string            `yaml:"file"`
	Save *autopublish.Rule `yaml:"save"`
	Once bool              `yaml:"once"`
	Want []struct {
		ID    string    `yaml:"id"`
		Start ruleStart `yaml:"start"`
	} `yaml:"want"`
	Keeps []string `yaml:"keeps"`
}

func loadRuleStarts(t *testing.T) []ruleStartCase {
	t.Helper()
	var f struct {
		RequiredNames []string        `yaml:"requiredNames"`
		Cases         []ruleStartCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(ruleStartsYAML, &f); err != nil {
		t.Fatal(err)
	}
	return f.Cases
}

// TestRulesHoldWhenTheyStarted runs testdata/rule-starts.yaml: which start each
// rule has after hooks.yaml is read, or a rule is saved, and that the start is
// in the file, so the next process reads the same one.
func TestRulesHoldWhenTheyStarted(t *testing.T) {
	t.Parallel()
	kept := map[string]time.Time{
		"a-start-in-the-future-stays":            time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC),
		"only-the-rule-without-a-start-gets-one": time.Date(2026, 1, 31, 9, 0, 0, 250e6, time.UTC),
	}
	for _, c := range loadRuleStarts(t) {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), autopublish.FileName)
			if err := os.WriteFile(path, []byte(c.File), 0o600); err != nil {
				t.Fatal(err)
			}
			before := time.Now().Truncate(time.Millisecond)
			if c.Save != nil {
				save := autopublish.Save
				if c.Once {
					save = autopublish.SaveOnce
				}
				if err := autopublish.Update(path, func(rules []autopublish.Rule) ([]autopublish.Rule, error) {
					return save(rules, *c.Save), nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			rules, err := autopublish.LoadForHook(path)
			if err != nil {
				t.Fatal(err)
			}
			after := time.Now()
			// A second read finds the starts the first one saved.
			again, err := autopublish.Load(path)
			if err != nil || len(again) != len(rules) || len(rules) != len(c.Want) {
				t.Fatalf("the rules read %+v, then %+v (%v); want %+v", rules, again, err, c.Want)
			}
			for i, want := range c.Want {
				since := rules[i].Since
				if rules[i].ID != want.ID || !again[i].Since.Equal(since) {
					t.Errorf("rule %d is %q started %v, then %v; want %q with one start", i, rules[i].ID, since, again[i].Since, want.ID)
				}
				switch want.Start {
				case ruleStartNow:
					if since.Before(before) || since.After(after) {
						t.Errorf("rule %q started %v; want the time of this change, %v", want.ID, since, before)
					}
				case ruleStartKept:
					start, ok := kept[c.Name]
					if !ok {
						start = time.Date(2026, 1, 31, 9, 0, 0, 0, time.UTC)
					}
					if !since.Equal(start) {
						t.Errorf("rule %q started %v; want the %v the file held", want.ID, since, start)
					}
				case ruleStartAbsent:
					if !since.IsZero() {
						t.Errorf("rule %q started %v; want no start", want.ID, since)
					}
				default:
					t.Fatalf("want.start %q is not kept, now, or none", want.Start)
				}
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range c.Keeps {
				if !strings.Contains(string(raw), line) {
					t.Errorf("the file lost %q:\n%s", line, raw)
				}
			}
		})
	}
}

// TestHookDecidesPerSession runs testdata/hook-decisions.yaml: which sessions a
// hook sends, and who the rules that count for each share it with.
func TestHookDecidesPerSession(t *testing.T) {
	t.Parallel()
	var f struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name string `yaml:"name"`
			Hook struct {
				RequireRule bool                    `yaml:"requireRule"`
				Event       schema.AutoPublishEvent `yaml:"event"`
				Since       time.Time               `yaml:"since"`
			} `yaml:"hook"`
			Rules     []autopublish.Rule `yaml:"rules"`
			Start     time.Time          `yaml:"start"`
			Published bool               `yaml:"published"`
			Want      struct {
				Sends       bool                 `yaml:"sends"`
				Collectives []schema.VillageUUID `yaml:"collectives"`
				Since       time.Time            `yaml:"since"`
			} `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(hookDecisionsYAML, &f); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			session := autopublish.Session{Repository: autopublish.Repository{Remote: "https://github.com/acme/tools.git"}, Published: c.Published}
			if !c.Start.IsZero() {
				session.StartMs = c.Start.UnixMilli()
			}
			hook := autopublish.Hook{RequireRule: c.Hook.RequireRule, Event: c.Hook.Event, Since: c.Hook.Since}
			decision, sends := hook.Decide(c.Rules, session)
			if sends != c.Want.Sends {
				t.Errorf("the hook sends the session = %v, want %v (%+v)", sends, c.Want.Sends, decision)
			}
			if !sameList(decision.Collectives, c.Want.Collectives) {
				t.Errorf("collectives = %v, want %v", decision.Collectives, c.Want.Collectives)
			}
			if since := hook.LeftOutSince(c.Rules, session); !since.Equal(c.Want.Since) {
				t.Errorf("only its earlier start leaves the session out, since %v; want %v", since, c.Want.Since)
			}
		})
	}
}

// TestAStartThatCannotBeSavedStopsAHook pins the read when the file's folder
// cannot be written: a hook's read fails and says so, and any other read
// returns the rules with no start, which no hook sends a session for.
func TestAStartThatCannotBeSavedStopsAHook(t *testing.T) {
	t.Parallel()
	c := loadRuleStarts(t)[0]
	dir := t.TempDir()
	path := filepath.Join(dir, autopublish.FileName)
	if err := os.WriteFile(path, []byte(c.File), 0o600); err != nil {
		t.Fatal(err)
	}
	// A folder where the lock file belongs refuses the write for every user,
	// where a read-only folder would not refuse root.
	if err := os.Mkdir(path+".lock", 0o700); err != nil {
		t.Fatal(err)
	}
	if rules, err := autopublish.LoadForHook(path); err == nil || !strings.Contains(err.Error(), "could not be saved") || !strings.Contains(err.Error(), path) {
		t.Fatalf("LoadForHook() = %+v, %v; want an error naming the file it could not write", rules, err)
	}
	rules, err := autopublish.Load(path)
	if err != nil || len(rules) != 1 || !rules[0].Since.IsZero() {
		t.Fatalf("Load() = %+v, %v; want the rule with no start", rules, err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != c.File {
		t.Fatalf("the file changed: %v\n%s", err, raw)
	}
}

// TestConcurrentReadsAgreeOnTheStart pins that processes reading the same rule
// for the first time together all get the one start the file ends with.
func TestConcurrentReadsAgreeOnTheStart(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), autopublish.FileName)
	if err := os.WriteFile(path, []byte(loadRuleStarts(t)[0].File), 0o600); err != nil {
		t.Fatal(err)
	}
	starts := make([]time.Time, 8)
	var readers sync.WaitGroup
	for i := range starts {
		readers.Go(func() {
			rules, err := autopublish.LoadForHook(path)
			if err != nil || len(rules) != 1 {
				t.Errorf("reader %d: %+v, %v", i, rules, err)
				return
			}
			starts[i] = rules[0].Since
		})
	}
	readers.Wait()
	rules, err := autopublish.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for i, start := range starts {
		if start.IsZero() || !start.Equal(rules[0].Since) {
			t.Errorf("reader %d got the start %v; the file holds %v", i, start, rules[0].Since)
		}
	}
}

// TestALinkedRulesFileStaysLinked pins a hooks.yaml kept elsewhere and linked
// into the config folder: the start is written where the file is kept.
func TestALinkedRulesFileStaysLinked(t *testing.T) {
	t.Parallel()
	kept, dir := filepath.Join(t.TempDir(), "kept.yaml"), t.TempDir()
	if err := os.WriteFile(kept, []byte(loadRuleStarts(t)[0].File), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, autopublish.FileName)
	if err := os.Symlink(kept, link); err != nil {
		t.Fatal(err)
	}
	if _, err := autopublish.LoadForHook(link); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(link); err != nil || target != kept {
		t.Fatalf("the link is %q, %v; want it to stay on %q", target, err, kept)
	}
	if raw, err := os.ReadFile(kept); err != nil || !strings.Contains(string(raw), "since:") {
		t.Fatalf("the kept file holds no start: %v\n%s", err, raw)
	}
}
