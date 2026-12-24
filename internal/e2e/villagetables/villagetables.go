// Package villagetables classifies every table of the pinned Village for the
// warm-stack refresh, which clears the mutable ones between runs. It depends on
// nothing, so an ordinary pull request can check it in seconds.
package villagetables

import "strings"

// Mutable tables hold what a run wrote. The refresh truncates them together.
var Mutable = []string{
	"users", "groups", "group_members", "transcripts", "tags",
	"transcript_tags", "transcript_shares", "api_keys",
	"cli_auth_sessions", "user_github_orgs", "attestations",
	"annotations", "transcript_commits", "transcript_associations",
	"github_app_installations", "github_webhook_deliveries",
	"pull_request_attachments", "pull_request_attachment_transcripts",
	"collective_repositories", "repository_commits",
	"transcript_governance_events_audit",
	"owner_overrides", "transcript_share_attempts",
	"collective_invitations", "user_notification_emails",
	"user_daily_quotas", "integrity_flag_tombstones",
	"transcript_content_rewrites", "transcript_integrity_attempts",
	"transcript_integrity_inherited_flags", "transcript_integrity_results",
	"transcript_content_repairs", "transcript_retraction_audiences",
	"transcript_uploads", "transcript_upload_parts",
}

// MigrationVersions is the migration tool's own table. No migration creates it.
const MigrationVersions = "schema_migrations"

// Preserved tables are filled by migrations, so the refresh keeps them.
var Preserved = []string{MigrationVersions, "licenses", "governance_event_types"}

// SQLArray writes names as a PostgreSQL text array.
func SQLArray(names []string) string {
	return "ARRAY['" + strings.Join(names, "', '") + "']::text[]"
}
