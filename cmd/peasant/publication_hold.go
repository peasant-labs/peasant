package main

import (
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/peasant-labs/peasant/internal/privacyreview"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/redactchoice"
)

// undecidedPasswords looks for possible passwords that nobody has decided about
// in what a push by hand is about to send.
type undecidedPasswords struct {
	// answered is true when the person answered beforehand, with --yes. The push
	// then goes on, and says afterwards what it found.
	answered bool

	mu    sync.Mutex
	found map[string]int
}

// check is a push.PipelineConfig.PublicationHold. It returns why the session is
// not sent, or "".
func (u *undecidedPasswords) check(choices redactchoice.Set, publication *push.Publication) (string, error) {
	undecided, err := privacyreview.UndecidedPasswords(choices, publication)
	if err != nil {
		if u.answered {
			return "", nil
		}
		return "", err
	}
	if undecided == 0 {
		return "", nil
	}
	id := string(publication.Metadata.SessionID)
	if u.answered {
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.found == nil {
			u.found = map[string]int{}
		}
		u.found[id] = undecided
		return "", nil
	}
	verb := "is"
	if undecided > 1 {
		verb = "are"
	}
	return fmt.Sprintf("%s %s in it, and you have not decided to redact or leave in; %s, or publish as it is with --yes. An agent must not use --yes: the decision is yours", possiblePasswords(undecided), verb, listPasswords(id)), nil
}

// report says what a push that was answered beforehand published.
func (u *undecidedPasswords) report(w io.Writer, result *push.PushResult) {
	for _, session := range result.Sessions {
		sent := session.Status == push.PushStatusNew || session.Status == push.PushStatusUpdated
		if found := u.found[session.SessionID]; sent && found > 0 {
			fmt.Fprintf(w, "village push: session %s was published with %s in it that you have not decided about; %s\n", session.SessionID, possiblePasswords(found), listPasswords(session.SessionID))
		}
	}
}

func possiblePasswords(n int) string {
	if n == 1 {
		return "1 possible password"
	}
	return fmt.Sprintf("%d possible passwords", n)
}

func listPasswords(sessionID string) string {
	return fmt.Sprintf("list with `peasant sessions review --session %s --details`", sessionID)
}

// undecidedSessionsError makes a push that kept a session back for a possible
// password end as a failure, so a script does not take it for published.
func undecidedSessionsError(result *push.PushResult) error {
	held := 0
	for _, session := range result.Sessions {
		if session.HeldUndecided {
			held++
		}
	}
	switch held {
	case 0:
		return nil
	case 1:
		return errors.New("village push: 1 session was not published because of a possible password")
	}
	return fmt.Errorf("village push: %d sessions were not published because of possible passwords", held)
}
