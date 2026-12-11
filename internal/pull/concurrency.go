package pull

import "fmt"

// Bounded parallelism for a bulk pull's content reads.
//
// A bulk pull reads one transcript blob at a time per worker. The reads are
// latency-bound (one request per transcript to peasant online), so overlap
// is what shortens the run; the local write that follows each read is a
// single SQLite transaction per transcript (CommitPull), and SQLite's
// single writer serializes those commits while each transaction holds the
// writer only for its own rows. Parallel workers therefore never need a
// second write lane: reads overlap, writes still land one transaction at a
// time, and each transcript is scheduled exactly once, so two writes for
// the same transcript cannot interleave.
const (
	// DefaultPullConcurrency is how many content reads a bulk pull runs in
	// flight when the caller names no value. It sits just under the village
	// client's default connection pool (5 connections per host), and the
	// bulk pull sizes its pool to the resolved concurrency when that is
	// larger, so the reads it allows never queue behind the transport
	// waiting for a connection. It is a fixed, deliberately small bound: a pull's
	// remaining stages are already serialized by the store, and an
	// unbounded fan-out would buffer one served blob per worker (the
	// served-blob cap is 128 MiB) before any of them lands.
	DefaultPullConcurrency = 4

	// MaxPullConcurrency is the largest content-read parallelism a bulk
	// pull accepts. Twice the default: enough to overlap the reads with the
	// local stages, and small enough to bound the transient memory of
	// in-flight blobs (one served blob per worker), the connections opened
	// to peasant online, and the number of transcripts contending for the
	// store writer.
	MaxPullConcurrency = 8
)

// ResolvePullConcurrency resolves the effective content-read parallelism
// for a bulk pull from the caller's --concurrency flag.
//
// An unset flag (explicit == false) resolves to DefaultPullConcurrency. An
// explicitly set value must lie in [1, MaxPullConcurrency]; anything else
// is refused with the allowed range named, because 0 or negative
// parallelism can never make progress and a larger value would buffer more
// blobs in memory and open more connections than the bound allows. The value 1
// is the serial schedule: transcripts are read one at a time in listed
// order, exactly as a sequential run reads them.
func ResolvePullConcurrency(explicit bool, value int) (int, error) {
	if !explicit {
		return DefaultPullConcurrency, nil
	}
	if value < 1 || value > MaxPullConcurrency {
		return 0, fmt.Errorf(
			"--concurrency must be between 1 and %d (got %d): it bounds how many transcript content reads run in parallel during a bulk pull; pass --concurrency 1 to read serially in listed order",
			MaxPullConcurrency, value)
	}
	return value, nil
}
