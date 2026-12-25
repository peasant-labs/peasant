package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/spf13/cobra"
)

// openTarget is the session `peasant open` opens. source is set when open found
// the session itself; a session named with --session is located by the harvest.
type openTarget struct {
	id     ingest.SessionID
	source *ingest.KnownSource
}

// knownSources hands a found session's source to the harvest, so a session that
// cannot be searched by id is still the one that is recorded.
func (t openTarget) knownSources() map[ingest.SessionID]ingest.KnownSource {
	if t.source == nil {
		return nil
	}
	return map[ingest.SessionID]ingest.KnownSource{t.id: *t.source}
}

func foundTarget(session ingest.RecentSession) openTarget {
	return openTarget{id: session.ID, source: &ingest.KnownSource{Harness: session.Harness, Path: session.Path}}
}

// harnessSessionVariables are the environment variables a harness sets to its own
// session id for the commands it runs. Only a variable the harness documents, or
// sets in its published source, is listed:
//
//   - Claude Code documents it at https://code.claude.com/docs/en/env-vars. Its
//     subagents get the main session's id.
//   - Codex sets the thread's id in codex-rs/protocol/src/shell_environment.rs.
//     A subagent gets its own thread's id.
//   - OpenCode sets it in packages/core/src/tool/plugin/shell.ts.
//   - Pi documents it in packages/coding-agent/docs/environment-variables.md.
//
// Cursor, Strike and Antigravity CLI set none that could be confirmed.
var harnessSessionVariables = []struct {
	harness  ingest.Harness
	variable defaults.EnvVar
}{
	{ingest.HarnessClaudeCode, defaults.EnvClaudeCodeSessionID},
	{ingest.HarnessCodex, defaults.EnvCodexThreadID},
	{ingest.HarnessOpenCode, defaults.EnvOpenCodeSessionID},
	{ingest.HarnessPi, defaults.EnvPiSessionID},
}

// findOpenTarget finds the session to open when none was named: the one the
// calling harness names in the environment, else the newest one of this folder.
func findOpenTarget(cmd *cobra.Command, deps openDependencies) (openTarget, *openFailure) {
	sessionCheck := func(reason, fix string) (openTarget, *openFailure) {
		return openTarget{}, &openFailure{step: openStepSession, reason: reason, fix: fix}
	}
	named := peasantCommand(cmd, openCommandName, "--session", "<id>")

	type namedSession struct {
		harness ingest.Harness
		id      ingest.SessionID
	}
	var fromEnvironment []namedSession
	for _, entry := range harnessSessionVariables {
		raw := strings.TrimSpace(deps.getenv(entry.variable.String()))
		if raw == "" {
			continue
		}
		id, err := ingest.NewSessionID(raw)
		if err != nil {
			// The harness named a session. Opening another one instead would show
			// the wrong transcript without saying so.
			return sessionCheck(
				fmt.Sprintf("%s is set, but %s", entry.variable, sessionCheckReason(raw, err)),
				fmt.Sprintf("pass the session to open as `%s`, or unset %s to open the newest session of this folder", named, entry.variable))
		}
		fromEnvironment = append(fromEnvironment, namedSession{entry.harness, id})
	}

	cfg, err := loadRunConfig(cmd, resolveConfigPath(cmd), true)
	if err != nil {
		return sessionCheck("the configuration could not be read: "+firstErrorLine(err),
			fmt.Sprintf("correct %s, or pass the session to open as `%s`", resolveConfigPath(cmd), named))
	}
	finder := ingest.NewRecentSessionFinder(&ingest.OSFileSystem{}, &ingest.ExecGitResolver{}, ingest.DefaultAdapterRegistry, buildSourceConfigsTo(cfg, io.Discard))

	if len(fromEnvironment) > 0 {
		// One harness can run inside another, and then both name a session. The
		// inner one wrote last: the outer one waits for its command to end.
		target := openTarget{id: fromEnvironment[0].id}
		var newest ingest.RecentSession
		for _, candidate := range fromEnvironment {
			session, ok := finder.MainSession(cmd.Context(), candidate.harness, candidate.id)
			if ok && (!newest.Described || session.Activity.After(newest.Activity)) {
				newest, target = session, foundTarget(session)
			}
		}
		// A named session no source holds goes to the harvest as it is, which
		// reports every place it searched.
		return target, nil
	}

	folder, err := deps.workingDir()
	if err != nil {
		return sessionCheck("the current folder could not be read: "+firstErrorLine(err),
			fmt.Sprintf("change to an existing folder, or pass the session to open as `%s`", named))
	}
	session, ok, err := finder.NewestInFolder(cmd.Context(), folder)
	if ctxErr := cmd.Context().Err(); ctxErr != nil {
		return sessionCheck(fmt.Sprintf("canceled while looking for a session of %s (%v)", folder, ctxErr),
			fmt.Sprintf("run `%s` again", peasantCommand(cmd, openCommandName)))
	}
	if !ok {
		reason := "no session was found for " + folder
		if err != nil {
			reason += ", and " + strings.ReplaceAll(err.Error(), "\n", ", and ")
		}
		return sessionCheck(reason, fmt.Sprintf("find the session with `%s` and open it with `%s`, or browse every session with `%s`",
			peasantCommand(cmd, "sessions", "list"), named, peasantCommand(cmd, "web", "start")))
	}
	return foundTarget(session), nil
}
