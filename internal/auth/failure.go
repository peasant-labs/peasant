package auth

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
)

// LoginFailure is why a login did not finish. A login the person stopped, and
// one that was not needed, are not failures.
type LoginFailure string

const (
	// LoginFailureListen: no local port could be opened for the answer.
	LoginFailureListen LoginFailure = "no-local-port"
	// LoginFailureTimedOut: nothing came back within the wait.
	LoginFailureTimedOut LoginFailure = "no-answer"
	// LoginFailureDenied: the person refused the login on the provider's page.
	LoginFailureDenied LoginFailure = "refused-on-provider"
	// LoginFailureProvider: peasant online reported that it could not finish.
	LoginFailureProvider LoginFailure = "online-failed"
	// LoginFailureState: the answer belongs to another login attempt.
	LoginFailureState LoginFailure = "other-attempt"
	// LoginFailureNoCode: the answer carried no login code.
	LoginFailureNoCode LoginFailure = "no-login-code"
	// LoginFailureUnreachable: the check before the login, or the exchange
	// request, did not reach peasant online.
	LoginFailureUnreachable LoginFailure = "online-unreachable"
	// LoginFailureStatus: the check before the login, or the exchange, was
	// answered with an error status.
	LoginFailureStatus LoginFailure = "online-refused"
	// LoginFailureAnswer: the exchange answer could not be read.
	LoginFailureAnswer LoginFailure = "unreadable-answer"
	// LoginFailureStore: the login could not be read from or saved to this
	// computer.
	LoginFailureStore LoginFailure = "not-saved"
	// LoginFailureInternal: peasant could not start the login.
	LoginFailureInternal LoginFailure = "not-started"
)

// AllLoginFailures is the closed set.
var AllLoginFailures = []LoginFailure{
	LoginFailureListen,
	LoginFailureTimedOut,
	LoginFailureDenied,
	LoginFailureProvider,
	LoginFailureState,
	LoginFailureNoCode,
	LoginFailureUnreachable,
	LoginFailureStatus,
	LoginFailureAnswer,
	LoginFailureStore,
	LoginFailureInternal,
}

// IsValid reports whether f is a known failure.
func (f LoginFailure) IsValid() bool { return slices.Contains(AllLoginFailures, f) }

// String returns the stable token, or "unknown".
func (f LoginFailure) String() string {
	if f.IsValid() {
		return string(f)
	}
	return "unknown"
}

// LoginError is a login that did not finish. Its text is for the person: a
// cause in plain words and where the details are. The underlying error, which
// is not written for a person, is in the log file and in Unwrap.
type LoginError struct {
	Failure LoginFailure
	// Status is the HTTP status of a LoginFailureStatus.
	Status int
	// LogPath is the file with the details. It is empty when the file could not
	// be written.
	LogPath string
	// Err is what happened underneath. It may be nil.
	Err error
}

// Cause is the one-line reason, without a full stop.
func (e *LoginError) Cause() string {
	switch e.Failure {
	case LoginFailureListen:
		return "this computer could not open a port for the login"
	case LoginFailureTimedOut:
		return "nothing came back within " + LoginWaitWords()
	case LoginFailureDenied:
		return "the login was refused on github"
	case LoginFailureProvider:
		return "peasant online could not finish the login"
	case LoginFailureState:
		return "the answer belongs to another login"
	case LoginFailureNoCode:
		return "peasant online sent no login code"
	case LoginFailureUnreachable:
		return "this computer could not reach peasant online"
	case LoginFailureStatus:
		return fmt.Sprintf("peasant online answered with an error (status %d)", e.Status)
	case LoginFailureAnswer:
		return "peasant online sent an answer peasant could not read"
	case LoginFailureStore:
		return "the login could not be saved on this computer"
	default:
		return "peasant could not start the login"
	}
}

func (e *LoginError) Error() string {
	text := "log in didn't finish: " + e.Cause()
	if e.LogPath != "" {
		text += "\ndetails are in " + e.LogPath
	} else if e.Err != nil {
		text += "\n" + e.Err.Error()
	}
	return text
}

func (e *LoginError) Unwrap() error { return e.Err }

func loginFailure(failure LoginFailure, err error) *LoginError {
	return &LoginError{Failure: failure, Err: err}
}

// AsLoginError returns the login failure in err's chain.
func AsLoginError(err error) (*LoginError, bool) {
	var failure *LoginError
	ok := errors.As(err, &failure)
	return failure, ok
}

// LoginWaitWords is how long a login waits for the browser, in words. Every
// screen that states the wait reads it, so the words follow the constant.
func LoginWaitWords() string { return waitWords(defaults.LoginTimeout) }

func waitWords(wait time.Duration) string {
	count, unit := int(wait/time.Second), "second"
	if wait >= time.Minute && wait%time.Minute == 0 {
		count, unit = int(wait/time.Minute), "minute"
	}
	if count != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s", count, unit)
}
