//go:build unix

package ask

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// interruptEndsRead says whether ctrl+c makes a blocked read return. A unix
// read starts only when input is there, so none is blocked.
const interruptEndsRead = false

// inputReady reports whether a read of file would return without waiting. It
// waits up to timeout for that. select is used because poll does not work on
// /dev/tty on macOS. A file select cannot watch is reported as ready, so the
// read itself gives the reason.
func inputReady(file *os.File, timeout time.Duration) bool {
	fd := int(file.Fd())
	if fd < 0 || fd >= unix.FD_SETSIZE {
		return true
	}
	var set unix.FdSet
	set.Set(fd)
	limit := unix.NsecToTimeval(timeout.Nanoseconds())
	n, err := unix.Select(fd+1, &set, nil, nil, &limit)
	if err != nil {
		return !errors.Is(err, unix.EINTR)
	}
	return n > 0
}
