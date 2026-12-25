//go:build windows

package ask

import (
	"os"
	"time"
)

// interruptEndsRead says whether ctrl+c makes a blocked read return. The
// Windows console ends a waiting read at ctrl+c, with nothing read.
const interruptEndsRead = true

// inputReady always lets the read start: a console cannot say whether a whole
// line is there, and ctrl+c ends the read.
func inputReady(*os.File, time.Duration) bool { return true }
