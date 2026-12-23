package ingest

import "context"

// KindObservation is one classified record or content key observed while
// production code ingests a source record. It is the observation point the
// corpus census reads: the census is the union of these observations over the
// corpus, compared against the generated declarations.
type KindObservation struct {
	Harness   Harness
	Context   RecordKindContext
	Namespace string
	Kind      string
}

// KindObserver receives every classified key one production ingestion
// observes. An implementation must be safe for concurrent calls.
type KindObserver interface {
	ObserveKind(KindObservation)
}

type kindObserverContextKey struct{}
type kindRecordContextKey struct{}

// WithKindObserver attaches an observer to ctx. Production ingestion calls
// read it at each classification dispatch; an absent observer is a no-op.
func WithKindObserver(ctx context.Context, observer KindObserver) context.Context {
	if observer == nil {
		return ctx
	}
	return context.WithValue(ctx, kindObserverContextKey{}, observer)
}

// kindObserverFromContext returns the observer attached to ctx or nil.
func kindObserverFromContext(ctx context.Context) KindObserver {
	if ctx == nil {
		return nil
	}
	observer, _ := ctx.Value(kindObserverContextKey{}).(KindObserver)
	return observer
}

// withKindRecordContext marks which record-key context a shared parse path is
// observing under (retained-format-1 by default, native-generation when the
// managed candidate producer runs the same dispatch).
func withKindRecordContext(ctx context.Context, recordContext RecordKindContext) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, kindRecordContextKey{}, recordContext)
}

func kindRecordContextFrom(ctx context.Context) RecordKindContext {
	if ctx != nil {
		if recordContext, ok := ctx.Value(kindRecordContextKey{}).(RecordKindContext); ok && recordContext != "" {
			return recordContext
		}
	}
	return RecordKindRetained
}

func observeKind(ctx context.Context, harness Harness, recordContext RecordKindContext, namespace, kind string) {
	if kind == "" {
		return
	}
	observer := kindObserverFromContext(ctx)
	if observer == nil {
		return
	}
	observer.ObserveKind(KindObservation{Harness: harness, Context: recordContext, Namespace: namespace, Kind: kind})
}

func observeKindFrom(ctx context.Context, harness Harness, namespace, kind string) {
	observeKind(ctx, harness, kindRecordContextFrom(ctx), namespace, kind)
}
