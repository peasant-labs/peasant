package ingest

// ReadGroups sorts the sessions a run reads into named groups, so a caller that
// knows which project each session is listed under can show how far each one is.
// The groups are the caller's: the pipeline only counts them.
type ReadGroups struct {
	// Labels names the groups, in the order they are reported.
	Labels []string
	// Of is the index in Labels of each session's group.
	Of map[SessionID]int
	// Rest names the group of the sessions Of does not reach, reported last, so
	// the groups always add up to the run's total.
	Rest string
}

// GroupProgress is how many of one group's sessions the run has read.
type GroupProgress struct {
	Label string
	Total int
	Done  int
}

// readPlan is a run's sessions sorted into its groups.
type readPlan struct {
	counts []GroupProgress
	of     map[SessionID]int
}

// GroupReads asks for the sessions a run reads to be counted by group too. It is
// called before the run starts.
func (ps *ProgressState) GroupReads(groups ReadGroups) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.groups = &groups
}

// SnapshotReads returns the stages and, for a run whose reads are grouped, each
// group with a session to read. Both are one reading, so the groups add up to
// the reading stage's counts. No groups means that the run has none, or has not
// yet found what it will read.
func (ps *ProgressState) SnapshotReads() (map[Stage]StageProgress, []GroupProgress) {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	if ps.reads == nil {
		return ps.snapshotLocked(), nil
	}
	groups := make([]GroupProgress, 0, len(ps.reads.counts))
	for _, group := range ps.reads.counts {
		if group.Total > 0 {
			groups = append(groups, group)
		}
	}
	return ps.snapshotLocked(), groups
}

// planReads sorts the sessions a run is about to read into the groups it was
// asked for; nil when it was asked for none. A session the groups do not name,
// such as a helper session, counts under the session that started it, found
// through every discovered session: the starting session need not be read again.
func (ps *ProgressState) planReads(entries []DiffEntry, discovered []DiscoveredSession) *readPlan {
	if ps == nil {
		return nil
	}
	ps.mu.RLock()
	groups := ps.groups
	ps.mu.RUnlock()
	if groups == nil {
		return nil
	}
	parents := make(map[SessionID]SessionID, len(discovered))
	link := func(session DiscoveredSession) {
		if session.ParentUUID != nil {
			parents[session.SessionID] = *session.ParentUUID
		}
	}
	for _, session := range discovered {
		link(session)
	}
	for _, entry := range entries {
		link(entry.Session)
	}
	rest := len(groups.Labels)
	plan := &readPlan{counts: make([]GroupProgress, rest+1), of: make(map[SessionID]int, len(entries))}
	for i, label := range groups.Labels {
		plan.counts[i].Label = label
	}
	plan.counts[rest].Label = groups.Rest
	for _, entry := range entries {
		group := rest
		id := entry.Session.SessionID
		// A chain of starting sessions is never longer than the links there are,
		// so a damaged one that loops still ends.
		for range len(parents) + 1 {
			if found, ok := groups.Of[id]; ok {
				group = found
				break
			}
			parent, ok := parents[id]
			if !ok {
				break
			}
			id = parent
		}
		plan.of[entry.Session.SessionID] = group
		plan.counts[group].Total++
	}
	return plan
}

// advance counts sessions of one group as read.
func (plan *readPlan) advance(id SessionID, delta int) {
	if plan == nil || delta <= 0 {
		return
	}
	if group, ok := plan.of[id]; ok {
		plan.counts[group].Done += delta
	}
}
