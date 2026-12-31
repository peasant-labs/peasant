package defaults

// EnvVar is a typed environment variable name.
type EnvVar string

func (v EnvVar) String() string { return string(v) }

const (
	EnvXDGConfigHome EnvVar = "XDG_CONFIG_HOME"
	EnvXDGDataHome   EnvVar = "XDG_DATA_HOME"
	EnvXDGStateHome  EnvVar = "XDG_STATE_HOME"
	// The next four hold the calling harness's own session id. The harness sets
	// each one for the commands it runs; peasant only reads them.
	EnvClaudeCodeSessionID EnvVar = "CLAUDE_CODE_SESSION_ID"
	EnvCodexThreadID       EnvVar = "CODEX_THREAD_ID"
	EnvOpenCodeSessionID   EnvVar = "OPENCODE_SESSION_ID"
	EnvPiSessionID         EnvVar = "PI_SESSION_ID"
	EnvGoPrivate           EnvVar = "GOPRIVATE"
	// EnvSystemdServiceResult is set by systemd, and only for the ExecStop= and
	// ExecStopPost= commands of a service (systemd.exec(5)). peasant only reads
	// it.
	EnvSystemdServiceResult EnvVar = "SERVICE_RESULT"

	// EnvPeasantBin names the seam that supplies a prebuilt peasant binary
	// (plus optional arguments) in place of building one. Shared by the e2e
	// harness and the CLI test suite, so it lives here rather than being
	// re-declared per package.
	EnvPeasantBin EnvVar = "PEASANT_BIN"
	// EnvVillageRepo names the Village checkout the E2E harness runs against.
	EnvVillageRepo EnvVar = "VILLAGE_REPO"
)
