package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/schema"
)

// A scan GET /api/v1/sync/redactions refuses answers with a code from the
// schema's closed set, schema.SyncRedactionsErrorCode, and the status the
// schema declares for that code. The publish popup reads the code
// (web/src/lib/share/scanFailure.ts) and the request log names it, so a
// refusal is told apart without reading its message.

// scanCanceledCode is the request log's code for a scan whose client left, or
// whose server is shutting down, before it finished. It is this server's own
// and outside the schema's set, because no client receives the answer.
const scanCanceledCode = "scan_canceled"

// statusClientClosedRequest is the status the request log records for a scan
// its client left. It is the conventional "client closed request" status; no
// client receives it.
const statusClientClosedRequest = 499

// scanRefusal is the answer to a scan that did not finish: its status, its
// code, and the message the client shows or keeps behind its details. Only
// refusedScan and canceledScan build one, so the status is always the one its
// code answers with.
type scanRefusal struct {
	status  int
	code    string
	message string
}

// refusedScan is a refusal with a code from the schema's set, answered with the
// status the schema declares for it.
func refusedScan(code schema.SyncRedactionsErrorCode, message string) scanRefusal {
	return scanRefusal{status: code.HTTPStatus(), code: code.String(), message: message}
}

// canceledScan is the refusal of a scan whose client left.
var canceledScan = scanRefusal{status: statusClientClosedRequest, code: scanCanceledCode, message: "the scan stopped because its client left; nothing was sent"}

// refuseScan answers a scan that did not finish. The code reaches the client
// in the error envelope and the request log through writeAPIError.
func refuseScan(w http.ResponseWriter, refusal scanRefusal) {
	writeAPIError(w, refusal.status, refusal.message, refusal.code)
}

// failedScan is a scan that could not be prepared or run for a reason no other
// code names, such as a custom pattern that does not compile. Its message keeps
// the actionable cause.
func failedScan(message string) scanRefusal {
	return refusedScan(schema.SyncRedactionsErrorScanFailed, message)
}

// scanRefusalFor names why preparing or running the review scan failed. A
// request whose context has ended is a canceled scan, whatever error the pass
// it stopped in returned. A refusal the publication policy typed keeps its
// reason; anything else is a failed scan with its own message.
func scanRefusalFor(ctx context.Context, err error) scanRefusal {
	if ctx.Err() != nil {
		return canceledScan
	}
	if errors.Is(err, store.ErrSessionNotFound) {
		return refusedScan(schema.SyncRedactionsErrorSessionNotFound, err.Error())
	}
	// The size refusal carries the sizes the line names. It is read first, so
	// the line never depends on how the refusal was wrapped.
	var tooLarge *push.TooLargeToPublishError
	if errors.As(err, &tooLarge) {
		return refusedScan(schema.SyncRedactionsErrorTooLargeToPublish, tooLargeToPublishLine(tooLarge.DocumentBytes, tooLarge.CapBytes))
	}
	if reason, ok := push.NotReadyReasonOf(err); ok {
		// Keyed on the reason, as the push plan keys its verdicts
		// (cmd/peasant/cmd_push_selection.go).
		switch reason {
		case push.NotReadyTooLargeToPublish:
			// Push raises it with its sizes, read above. Without them it is
			// still too large, never a re-index; with no words, the client's
			// own line stands.
			return refusedScan(schema.SyncRedactionsErrorTooLargeToPublish, "")
		case push.NotReadyNoModelReply:
			return refusedScan(schema.SyncRedactionsErrorNoModelReply, err.Error())
		default:
			// A capture that needs ingest, a newer attempt kept beside the
			// last-good one, and any reason push adds later: re-indexing this
			// session is the action the popup offers. The push plan offers the
			// same re-index, and for a kept attempt also --last-good, which the
			// popup does not.
			return refusedScan(schema.SyncRedactionsErrorNeedsReindex, err.Error())
		}
	}
	// Stored evidence the strict publication reader refuses: re-indexing the
	// source writes it again. Both types name the owned field only, never
	// source bytes.
	var integrity *ingest.EvidenceIntegrityError
	var legacy *ingest.LegacyPositionUnavailableError
	if errors.As(err, &integrity) || errors.As(err, &legacy) {
		return refusedScan(schema.SyncRedactionsErrorNeedsReindex, err.Error())
	}
	return failedScan(err.Error())
}

// tooLargeToPublishLine is the popup's line for a session over the publication
// redaction cap: its size and the limit, in MiB, and that nothing was sent.
// Only this server knows both numbers, so it words the line.
func tooLargeToPublishLine(documentBytes, capBytes int) string {
	return fmt.Sprintf("this session is too big to publish: %s, and the limit is %s. nothing left this computer.", sizeOverCapMiB(documentBytes, capBytes), mebibytes(capBytes, math.Round))
}

// sizeOverCapMiB renders a size that is over its cap. It is rounded to one
// decimal like every other size, but rounded up when rounding would print it
// at or under the cap, so a session just over the limit never reads as equal
// to it.
func sizeOverCapMiB(sizeBytes, capBytes int) string {
	rounded := mebibytes(sizeBytes, math.Round)
	if sizeBytes > capBytes && rounded == mebibytes(capBytes, math.Round) {
		return mebibytes(sizeBytes, math.Ceil)
	}
	return rounded
}

// mebibytes renders a byte count in MiB with at most one decimal, rounding the
// tenths with round, and without a trailing ".0": 64 MiB, 80.1 MiB.
func mebibytes(n int, round func(float64) float64) string {
	tenths := round(float64(n) * 10 / (1 << 20))
	return strconv.FormatFloat(tenths/10, 'f', -1, 64) + " MiB"
}
