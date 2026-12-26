package store_test

import (
	"context"
	"embed"
	"testing"

	"github.com/peasant-labs/peasant/internal/testkit/contentparity"
)

//go:embed testdata/content_model_parity.yaml testdata/content_model_parity.manifest.yaml testdata/content_model_parity_goldens/*.json
var contentParityFixtures embed.FS

func LoadContentModelParityFixtures(t *testing.T) []contentparity.Case {
	t.Helper()
	sources, err := contentParityFixtures.ReadFile("testdata/content_model_parity.yaml")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := contentParityFixtures.ReadFile("testdata/content_model_parity.manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cases, err := contentparity.Load(sources, manifest)
	if err != nil {
		t.Fatal(err)
	}
	return cases
}

func TestContentModelParityFixtureManifest(t *testing.T) {
	LoadContentModelParityFixtures(t)
}

// The three named captures were regenerated when conversation-turn counting
// replaced stored projected-turn counting. System entries are harness
// bookkeeping and are not turns, and a depth-0 tool wrapper that is not
// projected is not a turn either. The captures were regenerated again when the
// payload gained conversationTurnCount beside turnCount: turnCount is the
// number of folded turns and conversationTurnCount is the allowed-list count
// (opencode-omitted-placeholder serves one tool turn and no conversation
// turn). Exact equality on the whole payload remains; only the count fields
// moved.
//
// The two first-message surfaces moved in unicode-preview-boundary and
// preview-only-capture-unbounded-shim when a shortened message began to end in
// "…". The leading messages, which origin rules match on, did not move.
//
// A publish surface holds no part peasant can't read; pi-carrier-v1 and
// retained-unknown-carrier pin that beside the detail and export surfaces, which
// keep it.
func TestContentModelParity(t *testing.T) {
	t.Parallel()
	for _, c := range LoadContentModelParityFixtures(t) {
		t.Run(c.Name, func(t *testing.T) {
			raw, err := contentParityFixtures.ReadFile("testdata/content_model_parity_goldens/" + c.Name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			golden, err := contentparity.LoadCorpus(raw)
			if err != nil {
				t.Fatal(err)
			}
			observed, err := contentparity.Run(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			if err = contentparity.Compare(golden, observed); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The mutation changes exactly one frozen surface, not the fixture source or
// writer. It proves that the comparator rejects a one-byte payload drift.
func TestContentModelParityByteMutation(t *testing.T) {
	c := LoadContentModelParityFixtures(t)[0]
	raw, err := contentParityFixtures.ReadFile("testdata/content_model_parity_goldens/" + c.Name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	golden, err := contentparity.LoadCorpus(raw)
	if err != nil {
		t.Fatal(err)
	}
	mutated := golden
	mutated.Detail.Bytes = append([]byte(nil), golden.Detail.Bytes...)
	if len(mutated.Detail.Bytes) == 0 {
		t.Fatal("mutation subject has no successful detail bytes")
	}
	mutated.Detail.Bytes[0] ^= 1
	if err = contentparity.Compare(golden, mutated); err == nil {
		t.Fatal("single-byte detail drift escaped the comparator")
	} else {
		t.Log(err)
	}
}
