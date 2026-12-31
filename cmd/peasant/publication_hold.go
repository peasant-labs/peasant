package main

import (
	"errors"
	"fmt"

	"github.com/peasant-labs/peasant/internal/privacyreview"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/redactchoice"
)

// holdUndecidedPasswords keeps a session back while it holds a possible password
// that nobody has decided about.
func holdUndecidedPasswords(choices redactchoice.Set, publication *push.Publication) (string, error) {
	undecided, err := privacyreview.UndecidedPasswords(choices, publication)
	if err != nil || undecided == 0 {
		return "", err
	}
	passwords := "1 possible password is"
	if undecided > 1 {
		passwords = fmt.Sprintf("%d possible passwords are", undecided)
	}
	return fmt.Sprintf("%s in it, and you have not decided to redact or leave in; list with `peasant sessions review --session %s --details`, or publish as it is with --yes", passwords, publication.Metadata.SessionID), nil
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
