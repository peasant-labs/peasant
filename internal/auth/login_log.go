package auth

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
)

// loginAttempt is what one login did, for its log file. It holds no code, no
// state, no token and no key: secrets lists the ones the attempt saw, so that
// the writer can take them out of any error text that quotes one.
type loginAttempt struct {
	villageURL string
	started    time.Time
	port       int
	browserErr error
	secrets    []string
}

// hide records a value that must never be written.
func (a *loginAttempt) hide(values ...string) {
	for _, value := range values {
		if value != "" {
			a.secrets = append(a.secrets, value)
		}
	}
}

// hiddenSecret stands where a login secret was.
const hiddenSecret = "[hidden]"

func (a *loginAttempt) scrub(text string) string {
	for _, secret := range a.secrets {
		text = strings.ReplaceAll(text, url.QueryEscape(secret), hiddenSecret)
		text = strings.ReplaceAll(text, secret, hiddenSecret)
	}
	return text
}

// maxLoginLogsPerSecond bounds the search for a free file name. Two logins
// cannot fail in one second more often than this.
const maxLoginLogsPerSecond = 100

// writeLoginLog writes the details of a failed login to
// <state>/logs/login--error--<time>.log, readable by this user only, and
// returns the path.
func writeLoginLog(stateHomeOverride string, attempt *loginAttempt, failure *LoginError, now time.Time) (string, error) {
	dir := filepath.Join(defaults.ResolveStateDirPathWith(stateHomeOverride).String(), "logs")
	if err := os.MkdirAll(dir, defaults.PrivateDirPerm); err != nil {
		return "", fmt.Errorf("create log directory %s: %w", dir, err)
	}
	var b strings.Builder
	line := func(name, value string) { fmt.Fprintf(&b, "%-9s %s\n", name, attempt.scrub(value)) }
	fmt.Fprintf(&b, "peasant login error log\n\n")
	line("time", now.Format(time.RFC3339))
	line("peasant", defaults.Version.String())
	line("system", runtime.GOOS+"/"+runtime.GOARCH)
	line("server", serverOnly(attempt.villageURL))
	line("cause", failure.Cause())
	line("kind", failure.Failure.String())
	line("waited", now.Sub(attempt.started).Round(time.Second).String()+" of "+defaults.LoginTimeout.String())
	if attempt.port != 0 {
		line("port", fmt.Sprintf("%d on this computer", attempt.port))
	}
	browser := "opened"
	if attempt.browserErr != nil {
		browser = "not opened: " + attempt.browserErr.Error()
	}
	line("browser", browser)
	if failure.Err != nil {
		line("error", failure.Err.Error())
	}
	b.WriteString("\nthis file holds no login code, token or key.\n")

	stamp := now.Format("2006-01-02T15-04-05")
	for n := 1; n <= maxLoginLogsPerSecond; n++ {
		name := "login--error--" + stamp
		if n > 1 {
			name += fmt.Sprintf("--%d", n)
		}
		path := filepath.Join(dir, name+".log")
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, defaults.PrivateFilePerm)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("create login log %s: %w", path, err)
		}
		_, writeErr := file.WriteString(b.String())
		if err := errors.Join(writeErr, file.Close()); err != nil {
			return "", fmt.Errorf("write login log %s: %w", path, err)
		}
		return path, nil
	}
	return "", fmt.Errorf("create login log in %s: %d files already carry the time %s", dir, maxLoginLogsPerSecond, stamp)
}

// serverOnly is the scheme and host of raw. A configured address can carry a
// user name and a password, and a query; none of those belong in a log.
func serverOnly(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return "an address peasant could not read"
	}
	return parsed.Scheme + "://" + parsed.Host
}
