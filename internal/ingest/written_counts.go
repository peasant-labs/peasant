package ingest

// WrittenCounts is how many sessions a run wrote: the ones the store did not
// hold before the run (New) and the ones it already held (Updated). Unchanged is
// how many it left as they were.
type WrittenCounts struct {
	New       int
	Updated   int
	Unchanged int
}

// Written counts what the run wrote, for a caller that reports it to a person.
//
// The summary files a session whose source was still being written under
// Active, though the run captures and stores it like any other session, and a
// session whose row an earlier run left without a transcript under Unchanged,
// though this run is the one that brought it in. A caller that reports "N
// sessions imported" must count those too, and the run does not know what the
// store held before it started. existed says whether the store held one
// session's transcript; the caller answers it from the store as it was before
// the run began. A session that failed, and one the saved selection left
// out, was not written and is not counted.
func (r *PipelineResult) Written(existed func(SessionID) bool) WrittenCounts {
	if r == nil {
		return WrittenCounts{}
	}
	counts := WrittenCounts{New: r.Summary.New, Updated: r.Summary.Updated, Unchanged: r.Summary.Unchanged}
	for _, session := range r.Sessions {
		written := session.WrittenStatus(existed)
		if written == session.Status || session.Failure() != nil {
			continue
		}
		switch written {
		case DiffNew:
			counts.New++
		case DiffUpdated:
			counts.Updated++
		}
		switch session.Status {
		case DiffUpdated:
			counts.Updated--
		case DiffUnchanged:
			counts.Unchanged--
		}
	}
	return counts
}

// WrittenStatus is the session's status for a caller that reports what the run
// did. A session whose source was still being written is new or updated, by
// whether the store held it before the run; see Written for existed. An
// unchanged session that got its transcript only now is new, and so is one that
// an earlier run saved as files only. Every other session, and one the saved
// selection left out, keeps its status.
func (r SessionResult) WrittenStatus(existed func(SessionID) bool) DiffStatus {
	late := (r.Status == DiffUnchanged || r.Status == DiffUpdated) && r.Indexed && !existed(r.SessionID)
	if r.ExcludedBySelection || r.Status != DiffActive && !late {
		return r.Status
	}
	if existed(r.SessionID) {
		return DiffUpdated
	}
	return DiffNew
}
