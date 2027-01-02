package discovery

import (
	"slices"
	"strings"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/onboarding"
)

// SessionListing is owned by onboarding.
type SessionListing = onboarding.SessionListing

// StageProgress reports progress for a single pipeline stage.
type StageProgress struct {
	Done   int
	Total  int
	Ended  bool
	HasErr bool
}

// ProviderDiscovery carries the inventory and configured state for one harness.
type ProviderDiscovery struct {
	SessionCount int
	Enabled      bool
	State        DiscoveryState
	Detail       string
	// Absent reports that no folder or file this harness is read from exists on
	// this computer. The scan of it is still a finished scan that found nothing.
	Absent bool
	// Unread are the folders of this harness that are there and could not be read.
	// Their sessions are missing from the list.
	Unread []string
}

// Unread lists the unread folders of every harness. It is empty, never nil, when a
// scan read them all.
func (i ProviderInventory) Unread() []string {
	folders := []string{}
	for _, found := range i {
		folders = append(folders, found.Unread...)
	}
	slices.Sort(folders)
	return folders
}

// UnreadNote says which folders of transcripts could not be read, or "" when a
// scan read them all.
func UnreadNote(folders []string) string {
	if len(folders) == 0 {
		return ""
	}
	return "couldn't read the sessions in these folders, so they aren't on the list: " + strings.Join(folders, ", ")
}

// DiscoveryState distinguishes an honest empty scan from a harness that could
// not be inspected. The zero value is ready for callers that construct
// inventory entries directly.
type DiscoveryState string

const (
	DiscoveryReady       DiscoveryState = ""
	DiscoveryUnavailable DiscoveryState = "unavailable"
	DiscoveryFailed      DiscoveryState = "failed"
)

// IsOperational reports that the harness was inspected.
func (s DiscoveryState) IsOperational() bool { return s == DiscoveryReady }

// ProviderInventory is the typed discovery result consumed by setup.
type ProviderInventory map[defaults.Harness]ProviderDiscovery

// SubagentRelation is the parent-to-subagent relation over the full discovered
// set, including sessions the picker never lists. It resolves a parent row's
// child count. Nothing named in the relation is rendered, becomes a selectable
// row, or reaches ingest.
//
// A key is present for every session discovery surfaced, with an empty value
// when that session spawned nothing. A lookup miss means discovery never
// surfaced that session, so a bare identifier cannot invent a child.
type SubagentRelation map[string][]string

// ProjectIdentity is owned by onboarding.
type ProjectIdentity = onboarding.ProjectIdentity

// PreparedSessionListing is owned by onboarding.
type PreparedSessionListing = onboarding.PreparedSessionListing

// ScanProgress receives phase and count updates while a scan runs. A nil
// progress value is ignored. Implementations must tolerate a nil receiver.
type ScanProgress interface {
	SetPhase(phase string)
	SetProgress(done, total int)
}

// ScanRereadProgress is an optional extension for a progress display that can
// name how many sources the current discovery has had to read again so far. A
// negative count means the current adapter does not report one.
type ScanRereadProgress interface {
	SetDiscoveryRequiredRereads(count int)
}
