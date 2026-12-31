package testutil

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strconv"

	"github.com/peasant-labs/schema"
)

// VillageTranscriptDetails is what a CollectiveVillage says about a transcript
// beside its audience. The zero value is an untitled transcript of the
// signed-in user that nothing started.
type VillageTranscriptDetails struct {
	Title string
	// Parent is the transcript that started it.
	Parent schema.TranscriptID
	// Agent puts it among the sessions an agent started, which the list counts
	// and leaves out.
	Agent bool
	// SomeoneElses gives it another owner.
	SomeoneElses bool
	// Private keeps it private, also while a collective lists it.
	Private bool
}

// VillageFault makes a CollectiveVillage fail matching requests.
type VillageFault struct {
	Method string `yaml:"method"`
	Path   string `yaml:"path"`
	// Status and Body are a refusal. With no Status the connection is lost.
	Status int    `yaml:"status"`
	Body   string `yaml:"body"`
	// Location sends the client elsewhere, with a redirect Status.
	Location string `yaml:"location"`
	// Applied does what was asked before it fails.
	Applied bool `yaml:"applied"`
	// Skip lets this many matching requests through first, and Times is how many
	// fail after them; 0 is every one.
	Skip  int `yaml:"skip"`
	Times int `yaml:"times"`

	seen int
}

// Fail adds a fault.
func (v *CollectiveVillage) Fail(fault VillageFault) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.faults = append(v.faults, &fault)
}

// AddTranscript puts a private transcript on the double, or gives one it holds
// these details.
func (v *CollectiveVillage) AddTranscript(id schema.TranscriptID, details VillageTranscriptDetails) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.transcripts[id] == nil {
		v.transcripts[id] = map[schema.VillageUUID]schema.VillageShareStatus{}
	}
	if v.described == nil {
		v.described = map[schema.TranscriptID]VillageTranscriptDetails{}
	}
	v.described[id] = details
}

// OnList calls hook after each answered transcript list, with how many the
// double has answered.
func (v *CollectiveVillage) OnList(hook func(answered int)) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.onList = hook
}

// Holds reports whether the double still has the transcript.
func (v *CollectiveVillage) Holds(id schema.TranscriptID) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.transcripts[id] != nil
}

// LeaveSubagents makes a deletion take the named transcript alone, as Village
// did before a deletion took the subagent transcripts too.
func (v *CollectiveVillage) LeaveSubagents() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.leavesSubagents = true
}

// DeleteAlso makes every deletion take this transcript along.
func (v *CollectiveVillage) DeleteAlso(id schema.TranscriptID) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.deletesAlso = append(v.deletesAlso, id)
}

// UnshareSubagents makes taking a transcript out of a collective take its
// subagent transcripts out as well.
func (v *CollectiveVillage) UnshareSubagents() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.unsharesSubagents = true
}

// NameNoPeople leaves the owner out of what the double says about a transcript,
// as a Village older than that field does.
func (v *CollectiveVillage) NameNoPeople() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.namesNoPeople = true
}

// KeepShared leaves a transcript shared after its last collective lost it, as a
// Village did before that made it private.
func (v *CollectiveVillage) KeepShared() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.keepsShared = true
}

// fault answers a request that a VillageFault matches.
func (v *CollectiveVillage) fault(w http.ResponseWriter, r *http.Request) bool {
	v.mu.Lock()
	var hit *VillageFault
	for _, fault := range v.faults {
		if fault.Method != r.Method || fault.Path != r.URL.Path {
			continue
		}
		fault.seen++
		if fault.seen > fault.Skip && (fault.Times == 0 || fault.seen <= fault.Skip+fault.Times) {
			hit = fault
			break
		}
	}
	v.mu.Unlock()
	if hit == nil {
		return false
	}
	if hit.Applied {
		v.answer(httptest.NewRecorder(), r)
	}
	if hit.Status != 0 {
		if hit.Location != "" {
			w.Header().Set("Location", hit.Location)
		}
		w.WriteHeader(hit.Status)
		_, _ = w.Write([]byte(hit.Body))
		return true
	}
	connection, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		v.t.Errorf("lose the connection of %s %s: %v", r.Method, r.URL.Path, err)
		return true
	}
	_ = connection.Close()
	return true
}

func (v *CollectiveVillage) titleLocked(id schema.TranscriptID) *string {
	if title := v.described[id].Title; title != "" {
		return &title
	}
	return nil
}

func (v *CollectiveVillage) ownerLocked(id schema.TranscriptID) schema.VillagePublicOwner {
	if v.described[id].SomeoneElses {
		return villageDoubleCreator
	}
	return schema.NewVillagePublicProfile(v.authenticatedUser.ID, v.authenticatedUser.GithubUsername, nil, nil)
}

// familyLocked is a transcript and the owner's subagent transcripts under it.
func (v *CollectiveVillage) familyLocked(id schema.TranscriptID) []schema.TranscriptID {
	family := []schema.TranscriptID{id}
	for i := 0; i < len(family); i++ {
		for child, details := range v.described {
			if details.Parent == family[i] && !details.SomeoneElses && !slices.Contains(family, child) {
				family = append(family, child)
			}
		}
	}
	return family
}

// withdrawLocked ends a live share of one transcript with one collective.
func (v *CollectiveVillage) withdrawLocked(transcript schema.TranscriptID, collective schema.VillageUUID) {
	switch v.transcripts[transcript][collective] {
	case schema.VillageShareStatusPending:
		// The real withdrawal SQL decides pending in place; only an approved
		// contribution's withdrawal opens a new ordinal.
		history := v.events[transcript][collective]
		event := &history[len(history)-1]
		event.Status = schema.VillageShareStatusRetracted
		event.DecidedByActor, _ = schema.VillageContributionAttemptActor(event.Status)
		decision := villageDoubleTime
		event.DecidedAt = &decision
		delete(v.transcripts[transcript], collective)
	case schema.VillageShareStatusApproved:
		v.recordLocked(transcript, collective, schema.VillageShareStatusRetracted)
	}
}

// deleteOwned deletes a transcript and every subagent transcript under it.
func (v *CollectiveVillage) deleteOwned(w http.ResponseWriter, id schema.TranscriptID) {
	v.mu.Lock()
	if v.transcripts[id] == nil {
		v.mu.Unlock()
		http.Error(w, `{"error":"Transcript not found"}`, http.StatusNotFound)
		return
	}
	if v.described[id].SomeoneElses {
		v.mu.Unlock()
		http.Error(w, `{"error":"Not the transcript owner"}`, http.StatusForbidden)
		return
	}
	gone := []schema.TranscriptID{id}
	if !v.leavesSubagents {
		gone = v.familyLocked(id)
	}
	gone = append(gone, v.deletesAlso...)
	for _, one := range gone {
		delete(v.described, one)
	}
	v.mu.Unlock()
	for _, one := range gone {
		v.DeleteTranscript(one)
	}
	_ = json.NewEncoder(w).Encode(schema.VillageStatusResponse{Status: "deleted"})
}

// listTranscripts answers the signed-in user's own list: the page asked for and
// the next one.
func (v *CollectiveVillage) listTranscripts(w http.ResponseWriter, r *http.Request) {
	defer func() {
		v.mu.Lock()
		v.lists++
		hook, answered := v.onList, v.lists
		v.mu.Unlock()
		if hook != nil {
			hook(answered)
		}
	}()
	query := r.URL.Query()
	page, _ := strconv.Atoi(query.Get("page"))
	perPage, _ := strconv.Atoi(query.Get("per_page"))
	v.mu.Lock()
	defer v.mu.Unlock()
	if query.Get("owner") != v.authenticatedUser.GithubUsername || page < 1 || perPage < 1 {
		v.t.Errorf("list request %s: the client must name its own account, a page and a page size", r.URL)
		http.Error(w, `{"error":"Invalid list"}`, http.StatusBadRequest)
		return
	}
	var ids []schema.TranscriptID
	agents := 0
	for id := range v.transcripts {
		details := v.described[id]
		if details.SomeoneElses {
			continue
		}
		if details.Agent {
			agents++
		}
		if details.Agent == (query.Get("origin") == string(schema.SessionOriginAgent)) {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	rows := func(from int) []schema.VillageTranscriptListRow {
		out := []schema.VillageTranscriptListRow{}
		for i := from; i < from+perPage && i < len(ids); i++ {
			row := schema.VillageTranscriptListRow{Owner: v.ownerLocked(ids[i]), OwnerOrgs: []schema.VillageListUserOrganization{}, Tags: []schema.VillageTag{}}
			row.Transcript.ID = ids[i]
			if parent := v.described[ids[i]].Parent; parent != "" && v.transcripts[parent] != nil {
				row.Transcript.ParentTranscriptID = &parent
			}
			out = append(out, row)
		}
		return out
	}
	_ = json.NewEncoder(w).Encode(schema.VillageTranscriptListResponse{
		Transcripts: rows((page - 1) * perPage), NextItems: rows(page * perPage),
		Total: len(ids), AgentTotal: agents, Page: page, PerPage: perPage,
	})
}
