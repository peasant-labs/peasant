package main

import (
	"errors"
	"fmt"
	"sync"

	"github.com/peasant-labs/peasant/internal/privacyreview"
	"github.com/peasant-labs/peasant/internal/push"
)

// unreviewedPasswords looks for possible passwords that nobody has decided about
// in what a push by hand is about to send.
type unreviewedPasswords struct {
	// answered is true when the person answered beforehand, with --yes. The push
	// then goes on, and says afterwards what it found.
	answered bool
	// otherwise is what else the person can do about a session that is held.
	otherwise string

	mu    sync.Mutex
	found map[string]privacyreview.Unreviewed
}

// check is a push.PipelineConfig.PublicationHold. It returns why the session is
// not sent, or "".
func (u *unreviewedPasswords) check(source push.PublicationSource, publication *push.Publication) (string, error) {
	found, err := privacyreview.LookThrough(source, publication)
	if err != nil {
		if u.answered {
			return "", nil // a failure to look does not stop a push that was answered
		}
		return "", err
	}
	id := string(publication.Metadata.SessionID)
	if reason := found.HoldReason(id); reason != "" && !u.answered {
		return reason + u.otherwise, nil
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.found == nil {
		u.found = map[string]privacyreview.Unreviewed{}
	}
	u.found[id] = found
	return "", nil
}

// report returns what to say about the sessions that were published.
func (u *unreviewedPasswords) report(result *push.PushResult) (lines []string) {
	if result == nil {
		return nil
	}
	for _, session := range result.Sessions {
		if session.Status != push.PushStatusNew && session.Status != push.PushStatusUpdated {
			continue
		}
		found := u.found[session.SessionID]
		if found.Undecided > 0 {
			lines = append(lines, fmt.Sprintf("session %s was published with %s in it that you have not decided about; %s", session.SessionID, possiblePasswords(found.Undecided), privacyreview.ListPasswords(session.SessionID)))
		}
		if found.Plain > 0 {
			lines = append(lines, fmt.Sprintf("session %s was published, and %s", session.SessionID, found.PlainPasswords()))
		}
	}
	return lines
}

func possiblePasswords(n int) string {
	if n == 1 {
		return "1 possible password"
	}
	return fmt.Sprintf("%d possible passwords", n)
}

// heldSessionsError makes a push that kept a session back until the person
// decides end as a failure, so a script does not take it for published.
func heldSessionsError(result *push.PushResult) error {
	held := 0
	for _, session := range result.Sessions {
		if session.HeldForPerson {
			held++
		}
	}
	switch held {
	case 0:
		return nil
	case 1:
		return errors.New("village push: 1 session was not published, because you have to decide something first")
	}
	return fmt.Errorf("village push: %d sessions were not published, because you have to decide something first", held)
}
