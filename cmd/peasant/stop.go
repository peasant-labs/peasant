package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/peasant-labs/peasant/internal/ask"
)

// stoppable is a context that ctrl+c or a terminate signal ends. Its cause then
// names the signal. Call the returned function to end it for another reason,
// and always when the work is over.
func stoppable(parent context.Context) (context.Context, context.CancelCauseFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go func() {
		defer signal.Stop(signals)
		select {
		case caught := <-signals:
			cancel(&ask.InterruptedError{Signal: caught})
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// stopped ends the output of a command a person stopped: one line that says
// what holds now, clear of the ^C the terminal left. cause is why the context
// ended. The error it returns gives the command the exit status of the signal,
// and is not printed again (quietInterruptedQuestions).
func stopped(out io.Writer, cause error, holds string) error {
	fmt.Fprintf(out, "\nstopped. %s.\n", holds)
	end := &ask.InterruptedError{Signal: os.Interrupt, Unchanged: holds}
	var interrupted *ask.InterruptedError
	if errors.As(cause, &interrupted) {
		end.Signal = interrupted.Signal
	}
	return end
}
