package main

import (
	"context"
	"io"
	"strings"

	"github.com/peasant-labs/peasant/internal/ask"
)

// readConsent asks one destructive [y/N] question and reports whether the
// answer consents. Only a line that is exactly "y" or "yes" consents,
// compared case-insensitively after trimming surrounding blanks, so "y extra"
// or "yes please" is refused instead of being read as its first word. Case and
// blanks are forgiven because they are typing slips that cannot change the
// answer's meaning; extra words can, so they are not. EOF or a read error is
// a refusal. The error is only ever the signal that ended the question;
// unchanged is what the person then reads the command did not do.
func readConsent(ctx context.Context, r io.Reader, w io.Writer, question, unchanged string) (bool, error) {
	line, err := ask.Line(ctx, r, w, question, unchanged)
	if ask.Interrupted(err) {
		return false, err
	}
	if err != nil {
		return false, nil
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	}
	return false, nil
}
