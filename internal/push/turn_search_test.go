package push

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/schema"
)

func searchedItem(turn int) schema.AnnotationPushItem {
	reason := `she said "entryIndex":0,"endIndex":2 and asked dana@example.com`
	return schema.AnnotationPushItem{
		TargetKind: schema.TargetEntry, TypeID: "research.friction_episode", Value: "bad_output", Reason: &reason, AnnotatorName: "judge",
		EntryTarget: &schema.AnnotationEntryTarget{SessionID: "11111111-1111-4111-8111-111111111111", EntryIndex: turn, EndIndex: turn + 2},
		Provenance:  &schema.Provenance{Method: "manual", Details: map[string]string{"entryIndex": "0"}},
	}
}

func hashOnTurn(turn int) string {
	item := searchedItem(turn)
	return item.ComputeContentHash()
}

// TestSearchTurnsFindsWhatTheContractHashes compares the templated document
// with the contract's own hash at the edges of each round.
func TestSearchTurnsFindsWhatTheContractHashes(t *testing.T) {
	t.Parallel()
	var wanted []string
	for _, round := range searchedTurns {
		wanted = append(wanted, hashOnTurn(round.from), hashOnTurn(round.to-1))
	}
	search := &turnSearch{item: searchedItem(12)}
	if err := searchTurns(t.Context(), []*turnSearch{search}, append(wanted, hashOnTurn(searchedTurns[len(searchedTurns)-1].to))); err != nil {
		t.Fatal(err)
	}
	if len(search.copies) != len(wanted) || !search.complete {
		t.Errorf("found %d copies, complete %v; want %d", len(search.copies), search.complete, len(wanted))
	}
}

// TestSearchTurnsLeavesTimeForThePush gives a push the time a Git hook gives it
// and more annotations than can be searched in it.
func TestSearchTurnsLeavesTimeForThePush(t *testing.T) {
	t.Parallel()
	const budget = 5 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), budget)
	defer cancel()
	var searches []*turnSearch
	for range 10_000 {
		searches = append(searches, &turnSearch{item: searchedItem(12)})
	}
	if err := searchTurns(ctx, searches, []string{hashOnTurn(3)}); err != nil {
		t.Fatal(err)
	}
	// The search may use a quarter. The rest of the margin is for a slow machine.
	if deadline, _ := ctx.Deadline(); time.Until(deadline) < budget/4 {
		t.Errorf("the search left %s of %s", time.Until(deadline), budget)
	}
}

func TestSearchTurnsStops(t *testing.T) {
	t.Parallel()
	// Without time, a search does not even encode its annotation. This one has
	// no turn, so encoding it would panic.
	expired, stop := context.WithTimeout(t.Context(), 0)
	defer stop()
	if finished, err := (&turnSearch{}).run(expired, 0, 5_000, nil); err != nil || finished {
		t.Errorf("a search that starts too late: finished %v, err %v", finished, err)
	}
	search := &turnSearch{item: searchedItem(12)}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := searchTurns(cancelled, []*turnSearch{search}, []string{hashOnTurn(3)}); !errors.Is(err, context.Canceled) || search.complete {
		t.Errorf("a cancelled search: err %v, complete %v", err, search.complete)
	}
	// The push has time left and the search has none.
	limited, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()
	if finished, err := search.run(limited, 0, 5_000, nil); err != nil || finished {
		t.Errorf("a search out of time: finished %v, err %v", finished, err)
	}
}

func TestSentAnnotationsRecord(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, sentAnnotationsFile)
	record := NewSentAnnotations(defaults.StateDirPath(dir), &auth.Credentials{VillageURL: "https://village.example", UserID: "one"})
	if err := record.add([]sentAnnotation{{AnnotationID: "a", ContentHash: hashOnTurn(1)}, {AnnotationID: "a", SearchedFor: record.account}}); err != nil {
		t.Fatal(err)
	}
	// A crash can cut a line short. That is no damage: nothing was sent for it.
	cut, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cut.WriteString("\n{\"annotationId\":\"b\",\"content"); err != nil {
		t.Fatal(err)
	}
	if err := cut.Close(); err != nil {
		t.Fatal(err)
	}
	// An older copy of the file can be open to everyone.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	held, err := record.load()
	if err != nil || len(held.hashes["a"]) != 1 || !held.searched["a"] {
		t.Errorf("the record holds %+v, err %v", held, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.PathSeparator == '/' && info.Mode().Perm() != defaults.PrivateFilePerm {
		t.Errorf("mode %o, want %o", info.Mode().Perm(), defaults.PrivateFilePerm)
	}
	if kept, _ := filepath.Glob(path + ".*"); len(kept) != 0 {
		t.Errorf("a line cut short set the record aside: %q", kept)
	}
	// Another account can hold copies this search did not look at.
	other, err := NewSentAnnotations(defaults.StateDirPath(dir), &auth.Credentials{VillageURL: "https://village.example", UserID: "two"}).load()
	if err != nil || len(other.hashes["a"]) != 1 || other.searched["a"] {
		t.Errorf("another account reads %+v, err %v", other, err)
	}
}
