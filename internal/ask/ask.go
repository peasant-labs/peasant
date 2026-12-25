// Package ask reads the answer to a question a command puts to a person at a
// terminal. It is the one place a command waits for such an answer, so ctrl+c
// and a terminate signal end every question the same way.
package ask

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

const (
	// pollInterval is how long one wait for input lasts before the signals are
	// looked at again.
	pollInterval = 50 * time.Millisecond
	// signalGrace is how long a cancelled context, or a read a signal ended,
	// waits for the signal behind it.
	signalGrace = 200 * time.Millisecond
)

// InterruptedError is a question a signal ended before it was answered.
type InterruptedError struct {
	// Signal is what ended the question.
	Signal os.Signal
	// Unchanged says what the command did not do.
	Unchanged string
}

func (e *InterruptedError) Error() string {
	return fmt.Sprintf("stopped at the question (%s): %s", e.Signal, e.Unchanged)
}

// Interrupted reports whether err is a question a signal ended.
func Interrupted(err error) bool {
	var interrupted *InterruptedError
	return errors.As(err, &interrupted)
}

// Line writes question to out and returns the line typed in reply, without its
// line ending. Closed input returns io.EOF with whatever was typed before it.
//
// ctrl+c, a terminate signal or a cancelled ctx ends the question at once: Line
// then ends the question's line, writes one line that says it stopped and that
// unchanged holds, and returns an *InterruptedError. unchanged is a clause such
// as "nothing was deleted". A ctx whose deadline passed ends it with ctx.Err().
//
// Line never reads past the end of the line, and it leaves no read behind when
// it returns early, so later input stays for the next question or the shell.
func Line(ctx context.Context, in io.Reader, out io.Writer, question, unchanged string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	signals := make(chan os.Signal, 1)
	if caught := stopSignals(); len(caught) > 0 {
		signal.Notify(signals, caught...)
	}
	fmt.Fprint(out, question)
	line, err := readLine(ctx, in, signals)
	// After Stop no signal can still be on its way to the channel, so one that
	// arrived with the end of the line is seen here and not lost.
	signal.Stop(signals)
	stopped := received(signals)
	var interrupted *InterruptedError
	switch {
	case errors.As(err, &interrupted):
	case stopped != nil:
		interrupted = &InterruptedError{Signal: stopped}
	case ctx.Err() != nil && errors.Is(err, ctx.Err()):
		fmt.Fprintln(out)
		return "", err
	default:
		return line, err
	}
	interrupted.Unchanged = unchanged
	fmt.Fprintf(out, "\nstopped. %s.\n", unchanged)
	return "", interrupted
}

// stopSignals are the signals that end a question, without the ones the
// process was started to ignore.
func stopSignals() []os.Signal {
	var caught []os.Signal
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		if !signal.Ignored(sig) {
			caught = append(caught, sig)
		}
	}
	return caught
}

// readLine reads byte by byte, so nothing after the line end is taken, and
// starts no read before input is there.
func readLine(ctx context.Context, in io.Reader, signals <-chan os.Signal) (string, error) {
	var line []byte
	var one [1]byte
	for {
		if err := waitForInput(ctx, in, signals); err != nil {
			return "", err
		}
		n, err := in.Read(one[:])
		if n > 0 {
			if one[0] == '\n' {
				if last := len(line) - 1; last >= 0 && line[last] == '\r' {
					line = line[:last]
				}
				return string(line), nil
			}
			line = append(line, one[0])
		}
		if err != nil {
			if interruptEndsRead {
				if sig := receivedWithin(signals, signalGrace); sig != nil {
					return "", &InterruptedError{Signal: sig}
				}
			}
			return string(line), err
		}
	}
}

// waitForInput returns nil when a read of in would not block, or when only the
// read itself can tell.
func waitForInput(ctx context.Context, in io.Reader, signals <-chan os.Signal) error {
	file, isFile := in.(*os.File)
	for {
		if sig := received(signals); sig != nil {
			return &InterruptedError{Signal: sig}
		}
		if ctx.Err() != nil {
			// The command catches the signals too, and its context can be
			// cancelled before this channel has the signal.
			sig := receivedWithin(signals, signalGrace)
			if sig == nil {
				if !errors.Is(ctx.Err(), context.Canceled) {
					return ctx.Err()
				}
				sig = os.Interrupt
			}
			return &InterruptedError{Signal: sig}
		}
		if !isFile || inputReady(file, pollInterval) {
			return nil
		}
	}
}

func received(signals <-chan os.Signal) os.Signal {
	select {
	case sig := <-signals:
		return sig
	default:
		return nil
	}
}

func receivedWithin(signals <-chan os.Signal, wait time.Duration) os.Signal {
	select {
	case sig := <-signals:
		return sig
	case <-time.After(wait):
		return nil
	}
}
