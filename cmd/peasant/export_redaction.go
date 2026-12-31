package main

import (
	"context"
	"fmt"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/export"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/redact"
	"github.com/spf13/cobra"
)

// unredactedFlag is the one way to export the full text.
const unredactedFlag = "unredacted"

// exportRedactionHelp ends the long help of every export command.
const exportRedactionHelp = `Peasant hides keys and passwords, emails and phone numbers, and your username
in file paths, the way it does when you publish. People's names, project names
and git links stay. --unredacted writes the full text instead.`

// unredactedNotice is the line an export prints on stderr when it wrote the
// full text.
const unredactedNotice = "this export is not redacted: keys, passwords, emails and your username stay in it."

func registerUnredacted(cmd *cobra.Command) {
	cmd.Flags().Bool(unredactedFlag, false, "Write the full text: keep keys, passwords, emails and your username in the export")
}

// exportRefusal names 'peasant export' in a refused redaction level.
var exportRefusal = redactionRefusalText{
	Operation: "peasant export",
	Step:      "before any session was read",
	Impact:    config.NothingExported,
	Nothing:   config.NothingExported,
}

// exportRedaction is what one export run hides.
type exportRedaction struct {
	cmd *cobra.Command
	// redactor is the configured engine, the one publishing uses. It is nil
	// only when the user asked for the full text.
	redactor redact.JSONRedactor
}

// newExportRedaction builds the redaction of one export run.
func newExportRedaction(cmd *cobra.Command) (exportRedaction, error) {
	unredacted, err := cmd.Flags().GetBool(unredactedFlag)
	if err != nil {
		return exportRedaction{}, err
	}
	if unredacted {
		return exportRedaction{cmd: cmd}, nil
	}
	built, err := buildRedactor(cmd, "", exportRefusal, func(path string) (*config.Config, error) {
		return loadRunConfig(cmd, path, true)
	})
	if err != nil {
		return exportRedaction{}, err
	}
	return exportRedaction{cmd: cmd, redactor: built.Redactor}, nil
}

func (r exportRedaction) fullText() bool { return r.redactor == nil }

// options is the session read this run makes.
func (r exportRedaction) options() export.Options {
	return export.Options{Redactor: r.redactor, FullText: r.fullText()}
}

// notice says once, after something was written, that it is the full text.
func (r exportRedaction) notice() {
	if r.fullText() {
		fmt.Fprintln(r.cmd.ErrOrStderr(), unredactedNotice)
	}
}

// redactExported hides what the run hides in a value that is not a session
// detail. what names the value in a refusal.
func redactExported[T any](r exportRedaction, value T, what string) (T, error) {
	if r.fullText() {
		return value, nil
	}
	return export.RedactExported(value, r.redactor, what)
}

// annotations hides what the run hides in exported annotations.
func (r exportRedaction) annotations(ctx context.Context, db *store.Store, annotations []export.ExportedAnnotation) ([]export.ExportedAnnotation, error) {
	if r.fullText() {
		return annotations, nil
	}
	types, err := db.ListAnnotationTypes(ctx, "", "")
	if err != nil {
		return nil, err
	}
	return export.RedactAnnotations(annotations, types, r.redactor)
}
