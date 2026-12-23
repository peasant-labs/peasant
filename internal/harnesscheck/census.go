package harnesscheck

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/peasant-labs/peasant/internal/ingest"
)

type observationKey struct {
	Harness   string
	Context   string
	Namespace string
	Kind      string
}

// KindCollector accumulates the classified keys observed while production code
// ingests every corpus fixture. It is the census observation point's sink.
type KindCollector struct {
	mu      sync.Mutex
	seen    map[observationKey]struct{}
	session map[observationKey]string
	current string
}

// NewKindCollector returns an empty collector.
func NewKindCollector() *KindCollector {
	return &KindCollector{seen: make(map[observationKey]struct{}), session: make(map[observationKey]string)}
}

// SetSession names the fixture or session currently being classified so an
// unclassified kind can name the session that produced it.
func (c *KindCollector) SetSession(session string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.current = session
}

// ObserveKind implements ingest.KindObserver.
func (c *KindCollector) ObserveKind(observation ingest.KindObservation) {
	if observation.Kind == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := observationKey{Harness: string(observation.Harness), Context: string(observation.Context), Namespace: observation.Namespace, Kind: observation.Kind}
	c.seen[key] = struct{}{}
	if c.current != "" {
		if _, recorded := c.session[key]; !recorded {
			c.session[key] = c.current
		}
	}
}

// AddRetainedUnknown records retained-unknown evidence under its harness and
// namespace, since the fallback classified nothing.
func (c *KindCollector) AddRetainedUnknown(harness, namespace, kind string) {
	c.ObserveKind(ingest.KindObservation{Harness: ingest.Harness(harness), Context: ingest.RecordKindRetained, Namespace: namespace, Kind: kind})
}

// CensusAnalysis compares observed keys with the generated declarations.
type CensusAnalysis struct {
	Observed            []string
	Unclassified        []UnclassifiedKind
	UnclassifiedSession string
	Missing             []string
}

func canonicalKey(context, namespace, kind string) string {
	return context + "/" + namespace + "/" + kind
}

// Analyze resolves every observed concrete key against the registry
// declarations for one harness. A key the declarations do not classify is
// unclassified; a represented key no fixture observed is missing. The
// represented set is never relaxed at runtime.
func (c *KindCollector) Analyze(harness string) (CensusAnalysis, error) {
	registry, err := ingest.LoadRecordKindRegistry()
	if err != nil {
		return CensusAnalysis{}, fmt.Errorf("census: load declarations: %w", err)
	}
	section, ok := registry.Harnesses[ingest.Harness(harness)]
	if !ok {
		return CensusAnalysis{}, fmt.Errorf("census: harness %q has no record-kind declarations", harness)
	}
	represented := make(map[string]bool)
	for _, inventory := range section.Inventories {
		for _, kind := range inventory.Kinds {
			if kind.Status == ingest.RecordKindRepresented {
				represented[canonicalKey(string(inventory.Context), inventory.Namespace, kind.Kind)] = true
			}
		}
	}
	observed := make(map[string]bool)
	unclassified := make(map[UnclassifiedKind]bool)
	c.mu.Lock()
	keys := make([]observationKey, 0, len(c.seen))
	for key := range c.seen {
		keys = append(keys, key)
	}
	sessions := make(map[observationKey]string, len(c.session))
	for key, session := range c.session {
		sessions[key] = session
	}
	c.mu.Unlock()
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Context != keys[j].Context {
			return keys[i].Context < keys[j].Context
		}
		if keys[i].Namespace != keys[j].Namespace {
			return keys[i].Namespace < keys[j].Namespace
		}
		return keys[i].Kind < keys[j].Kind
	})
	analysis := CensusAnalysis{}
	for _, key := range keys {
		if key.Harness != harness {
			continue
		}
		declared := section.Lookup(ingest.RecordKindContext(key.Context), key.Namespace, key.Kind)
		if declared.Status == ingest.RecordKindRetainedUnknown {
			// Lookup returns the fallback for an undeclared key. A kind that
			// the declarations classify in another context is declared
			// vocabulary, merely not interpreted in this context; a kind no
			// context classifies is unclassified and fails the pass bar.
			if declaresAnyContext(section, key.Namespace, key.Kind) {
				continue
			}
			unclassified[UnclassifiedKind{Context: key.Context, Namespace: key.Namespace, Kind: key.Kind}] = true
			if analysis.UnclassifiedSession == "" {
				analysis.UnclassifiedSession = sessions[key]
			}
			continue
		}
		observed[canonicalKey(string(declared.Context), declared.Namespace, declared.Kind)] = true
	}
	for key := range observed {
		if represented[key] {
			analysis.Observed = append(analysis.Observed, key)
		}
	}
	sort.Strings(analysis.Observed)
	for key := range represented {
		if !observed[key] {
			analysis.Missing = append(analysis.Missing, key)
		}
	}
	sort.Strings(analysis.Missing)
	for item := range unclassified {
		analysis.Unclassified = append(analysis.Unclassified, item)
	}
	sort.Slice(analysis.Unclassified, func(i, j int) bool {
		a, b := analysis.Unclassified[i], analysis.Unclassified[j]
		return strings.Join([]string{a.Context, a.Namespace, a.Kind}, "\x00") < strings.Join([]string{b.Context, b.Namespace, b.Kind}, "\x00")
	})
	return analysis, nil
}

// declaresAnyContext reports whether any context inventories declare the
// namespace and kind, using the registry's own lookup for both contexts.
func declaresAnyContext(h ingest.RecordKindHarness, namespace, kind string) bool {
	for _, context := range []ingest.RecordKindContext{ingest.RecordKindRetained, ingest.RecordKindNative} {
		if h.Lookup(context, namespace, kind).Status != ingest.RecordKindRetainedUnknown {
			return true
		}
	}
	return false
}
