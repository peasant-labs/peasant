package push

import (
	"bytes"
	"context"
	"crypto/sha3"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"runtime"
	"strconv"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/schema"
)

// searchedTurns are the turns a turnSearch tries, in rounds. Nearly every
// session ends within the first round, so all annotations get that one before
// any gets the next.
var searchedTurns = [...]struct{ from, to int }{{0, 5_000}, {5_000, 50_000}}

// searchShare is the part of the time a push has left that its searches may
// use. A Git hook gives the whole push a few seconds.
const searchShare = 4

// turnSearch looks for the copies of one annotation, in its stored form, that
// Village holds on other turns of its session. A re-index can move an annotation after
// an older version published it. The old turn is not kept, but it is part of
// the hash, so the copy is found by trying each turn.
type turnSearch struct {
	annotationID string
	item         schema.AnnotationPushItem
	// madeOn, when set, limits the search to the turn the annotation was made
	// on. Any other copy could be another annotation with the same text.
	madeOn func(turn int) bool
	// copies are the hashes found.
	copies []string
	// complete is false when the time ran out first.
	complete bool
}

// searchTurns runs the searches for the hashes in wanted. It stops early when
// ctx ends, which is an error, or when the push needs its remaining time, which
// is not: the searches left are incomplete, and a later push runs them again.
func searchTurns(ctx context.Context, searches []*turnSearch, wanted []string) error {
	if len(searches) == 0 || len(wanted) == 0 {
		return nil
	}
	hashes := make(map[[32]byte]string, len(wanted))
	for _, hash := range wanted {
		var sum [32]byte
		if n, err := hex.Decode(sum[:], []byte(hash)); err == nil && n == len(sum) {
			hashes[sum] = hash
		}
	}
	limited := ctx
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		limited, cancel = context.WithTimeout(ctx, time.Until(deadline)/searchShare)
		defer cancel()
	}
	for round, turns := range searchedTurns {
		group := errgroup.Group{}
		group.SetLimit(runtime.GOMAXPROCS(0))
		for _, search := range searches {
			if limited.Err() != nil {
				break
			}
			group.Go(func() error {
				finished, err := search.run(limited, turns.from, turns.to, hashes)
				search.complete = finished && round == len(searchedTurns)-1
				return err
			})
		}
		if err := group.Wait(); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// run tries the turns [from, to). It reports whether it tried them all.
func (s *turnSearch) run(ctx context.Context, from, to int, wanted map[[32]byte]string) (bool, error) {
	if ctx.Err() != nil {
		return false, nil
	}
	before, after, width, err := turnTemplate(s.item)
	if err != nil {
		return false, err
	}
	document := make([]byte, 0, len(before)+len(after)+32)
	for turn := from; turn < to; turn++ {
		if turn%512 == 0 && ctx.Err() != nil {
			return false, nil
		}
		document = append(document[:0], before...)
		document = strconv.AppendInt(document, int64(turn), 10)
		document = append(document, turnTemplateEnd...)
		document = strconv.AppendInt(document, int64(turn+width), 10)
		document = append(document, after...)
		if hash, ok := wanted[sha3.Sum256(document)]; ok && (s.madeOn == nil || s.madeOn(turn)) {
			s.copies = append(s.copies, hash)
		}
	}
	return true, nil
}

const turnTemplateEnd = `,"endIndex":`

// turnTemplate splits the document that schema's ComputeContentHash hashes
// around the two numbers that differ between turns. Encoding it once instead
// of once for each turn takes away a good part of the time. A quote inside a
// text is escaped, so no text can look like the part it splits at.
func turnTemplate(item schema.AnnotationPushItem) (before, after []byte, width int, err error) {
	width = item.EntryTarget.EndIndex - item.EntryTarget.EntryIndex
	target := *item.EntryTarget
	target.EntryIndex, target.EndIndex = 0, width
	item.EntryTarget, item.ContentHash = &target, ""
	document, err := json.Marshal(&item)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("encode an annotation to look for its older copies: %w", err)
	}
	start := `"entryIndex":`
	before, after, found := bytes.Cut(document, []byte(start+"0"+turnTemplateEnd+strconv.Itoa(width)))
	if !found {
		return nil, nil, 0, fmt.Errorf("look for the older copies of an annotation: its encoded form has no turn")
	}
	return append(bytes.Clone(before), start...), after, width, nil
}

// madeOnTurn returns a test for the turn that row was made on, or nil when the
// store kept no hash that proves it. Only an import and Peasant's own rules
// keep one. It can leave out the end of the span and the provenance.
func madeOnTurn(row ingest.AnnotationPushRow) func(turn int) bool {
	if row.ContentHash == nil || row.EntryIndex == nil || row.EntryEndIndex == nil {
		return nil
	}
	width := *row.EntryEndIndex - *row.EntryIndex
	return func(turn int) bool {
		end := turn + width
		for _, end := range []*int{&end, nil} {
			for _, provenance := range []*schema.Provenance{nil, row.Provenance} {
				if *row.ContentHash == schema.ComputeAnnotationHash(row.AnnotationTypeID, row.AnnotatorID, row.Value, row.SessionID, &turn, end, row.Confidence, row.Reason, provenance) {
					return true
				}
			}
		}
		return false
	}
}
