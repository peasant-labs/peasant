package main

import (
	"github.com/spf13/cobra"

	"github.com/peasant-labs/peasant/internal/village"
)

// readableRefusals makes every command under cmd end with the sentence peasant
// online wrote for people when it refused a request with one, instead of the
// operation, the status and the address around it. What a command writes under
// --json and to its log keeps all of that.
func readableRefusals(cmd *cobra.Command) {
	for _, sub := range cmd.Commands() {
		if run := sub.RunE; run != nil {
			sub.RunE = func(c *cobra.Command, args []string) error {
				if ctx := c.Context(); ctx != nil {
					c.SetContext(village.WithRefusals(ctx))
				}
				return forPeople(run(c, args))
			}
		}
		readableRefusals(sub)
	}
}

// forPeople returns err with the text a person should read. The exit status
// and every errors.As still see err itself.
func forPeople(err error) error {
	if err == nil {
		return nil
	}
	text := village.ForPeople(err)
	if text == err.Error() {
		return err
	}
	return &readableError{text: text, cause: err}
}

type readableError struct {
	text  string
	cause error
}

func (e *readableError) Error() string { return e.text }
func (e *readableError) Unwrap() error { return e.cause }
