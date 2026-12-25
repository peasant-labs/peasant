package api

import (
	"sync"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/schema"
)

// signInFailure is why the last login this server started ended without a
// login. A page that waits for the login polls it. It lives in memory: the
// exact cause is in the login's log file.
type signInFailure struct {
	mu     sync.Mutex
	last   int
	reason schema.SyncLoginFailure
}

// begin counts a new login and forgets the reason of the one before it.
func (f *signInFailure) begin() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.last++
	f.reason = ""
	return f.last
}

// end keeps why a login failed, unless a later one was started since.
func (f *signInFailure) end(login int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if login == f.last {
		f.reason = syncLoginFailure(err)
	}
}

func (f *signInFailure) read() schema.SyncLoginFailure {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reason
}

// syncLoginFailure is what a waiting page is told about a login that started
// and failed. Causes that call for the same words share one reason.
func syncLoginFailure(err error) schema.SyncLoginFailure {
	failure, ok := auth.AsLoginError(err)
	if !ok {
		return schema.SyncLoginFailureOnlineFailed
	}
	switch failure.Failure {
	case auth.LoginFailureTimedOut, auth.LoginFailureState:
		return schema.SyncLoginFailureNoAnswer
	case auth.LoginFailureDenied:
		return schema.SyncLoginFailureRefusedOnProvider
	case auth.LoginFailureUnreachable:
		return schema.SyncLoginFailureOnlineUnreachable
	case auth.LoginFailureStore:
		return schema.SyncLoginFailureNotSaved
	default:
		return schema.SyncLoginFailureOnlineFailed
	}
}
