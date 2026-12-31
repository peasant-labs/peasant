package village_test

import (
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/village"
)

//go:embed testdata/refusals.yaml
var refusalsYAML []byte

func TestRefusalsForPeopleAndForTheLog(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name string `yaml:"name"`
			Body string `yaml:"body"`
			// Repeat puts this many words where the body says REPEAT, for a
			// message only the log should hold whole.
			Repeat int    `yaml:"repeat"`
			People string `yaml:"people"`
			Log    string `yaml:"log"`
			// Excerpt is what the log adds about an answer without error text.
			Excerpt string `yaml:"excerpt"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(refusalsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			body := c.Body
			if c.Repeat > 0 {
				words := strings.Repeat("very ", c.Repeat)
				body = strings.Replace(body, "REPEAT", words, 1)
				c.Log = "do the thing: peasant online returned 409: This is " + words + "refused."
				if c.Body == "REPEAT" {
					c.Log = "do the thing: peasant online returned 409: no error text"
					c.Excerpt = words[:200] + "..."
				}
				c.People = c.Log
			}
			err := village.RefusedForTest("do the thing: ", http.StatusConflict, []byte(body))
			if err.Error() != c.Log {
				t.Errorf("log = %q, want %q", err.Error(), c.Log)
			}
			kept := c.Log
			if c.Excerpt != "" {
				kept += fmt.Sprintf(" (the answer began: %q)", c.Excerpt)
			}
			if got := village.ForLog(err); got != kept {
				t.Errorf("for the log = %q, want %q", got, kept)
			}
			if got := village.ForPeople(fmt.Errorf("upload: %w", err)); got != c.People && got != "upload: "+c.People {
				t.Errorf("for people = %q, want %q", got, c.People)
			}
		})
	}
}

// TestForPeopleKeepsEveryJoinedFailure pins that one readable refusal does not
// hide the failure beside it.
func TestForPeopleKeepsEveryJoinedFailure(t *testing.T) {
	t.Parallel()
	refusal := village.RefusedForTest("upload: ", http.StatusConflict, []byte(`{"error":"This is refused."}`))
	joined := errors.Join(refusal, errors.New("disk full"))
	if got, want := village.ForPeople(joined), "This is refused.\ndisk full"; got != want {
		t.Errorf("for people = %q, want %q", got, want)
	}
}

// TestRememberedRefusalsReplaceTheirText covers results that carry only the
// text of an error.
func TestRememberedRefusalsReplaceTheirText(t *testing.T) {
	t.Parallel()
	ctx := village.WithRefusals(t.Context())
	err := village.StatusErrorForTest(ctx, "share", "/x", http.StatusConflict, []byte(`{"error":"This is closed."}`))
	refusals := village.RefusalsFrom(ctx)
	if got := refusals.ForPeople("nothing was shared: " + err.Error()); got != "This is closed." {
		t.Errorf("bare failure = %q", got)
	}
	if got := refusals.ForPeople("it stayed private; " + err.Error()); got != "it stayed private; This is closed." {
		t.Errorf("failure with a fact beside it = %q", got)
	}
	if got := village.RefusalsFrom(t.Context()).ForPeople("as it was"); got != "as it was" {
		t.Errorf("without remembered refusals = %q", got)
	}
}
