package ingest

import (
	"encoding/json"

	"github.com/peasant-labs/schema"
)

// LeaveOutUnreadParts returns the entries without the source parts peasant
// could not read, and how many parts that left out. It is the one owner of what
// publication leaves out: a part no surface can show cannot be reviewed, so it
// is not published. The stored entries are not changed.
//
// A row that held nothing else is dropped, because without its evidence it
// would read as an empty system turn. A row that also holds readable content
// keeps it. Damaged evidence is an error, never a smaller count.
func LeaveOutUnreadParts(entries []schema.SessionEntry) ([]schema.SessionEntry, int, error) {
	leftOut := 0
	out := make([]schema.SessionEntry, 0, len(entries))
	for _, entry := range entries {
		records, err := RetainedUnknownOf(entry)
		if err != nil {
			return nil, 0, err
		}
		if len(records) == 0 {
			out = append(out, entry)
			continue
		}
		leftOut += len(records)
		if IsRetainedUnknownCarrier(entry) && !IsPiCarrier(entry) {
			continue
		}
		entry.Extra, err = extraWithoutUnread(*entry.Extra)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, entry)
	}
	return out, leftOut, nil
}

func extraWithoutUnread(extra string) (*string, error) {
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(extra), &fields); err != nil {
		return nil, &EvidenceIntegrityError{Field: "extra"}
	}
	delete(fields, retainedUnknownKey)
	if len(fields) == 0 {
		return nil, nil
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	text := string(encoded)
	return &text, nil
}
