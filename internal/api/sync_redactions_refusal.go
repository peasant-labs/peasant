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
)

// scanRefusalCode names why GET /api/v1/sync/redactions did not scan a
// session. The codes are this server's own and are not part of the schema:
// the publish popup reads them (web/src/lib/share/scanFailure.ts) and the
// request log names them, so a refusal is told apart without reading its
// message.
type scanRefusalCode string

const (
	// scanRefusalSessionNotFound is a session the store does not hold, such as
	// one removed while the popup showed it.
	scanRefusalSessionNotFound scanRefusalCode = "session_not_found"
	// scanRefusalTooLarge is a session whose publication document is over the
	// redaction input cap. No re-index makes it smaller.
	scanRefusalTooLarge scanRefusalCode = "too_large_to_publish"
	// scanRefusalNeedsReindex is a session whose stored index the publication
	// reader refuses and a re-index of this session can rewrite: a capture
	// that is not verified, a newer incomplete attempt, missing model
	// evidence, or stored evidence the strict reader does not accept.
	scanRefusalNeedsReindex scanRefusalCode = "session_needs_reindex"
	// scanRefusalNoModelReply is a session that has not reached a model. A
	// re-index cannot add one; only a later reply in the session can, so it
	// stays unpublishable until then.
	scanRefusalNoModelReply scanRefusalCode = "no_model_reply"
	// scanRefusalFailed is every other failure to prepare the review. Its
	// message keeps the actionable cause.
	scanRefusalFailed scanRefusalCode = "scan_failed"
	// scanRefusalCanceled is a scan whose client left, or whose server is
	// shutting down, before it finished. Nobody reads the answer; the code
	// tells the request log why the scan stopped.
	scanRefusalCanceled scanRefusalCode = "scan_canceled"
)

// allScanRefusalCodes is every scanRefusalCode, in the order the fixture lists
// them. The fixture's codes are held equal to it, and the web parses exactly
// the answered ones, so a code added here without a case fails both tests.
var allScanRefusalCodes = []scanRefusalCode{
	scanRefusalSessionNotFound,
	scanRefusalTooLarge,
	scanRefusalNeedsReindex,
	scanRefusalNoModelReply,
	scanRefusalFailed,
	scanRefusalCanceled,
}

// String returns the wire value of the code.
func (c scanRefusalCode) String() string { return string(c) }

// statusClientClosedRequest is the status the request log records for a scan
// its client left. It is the conventional "client closed request" status; no
// client receives it.
const statusClientClosedRequest = 499

// scanRefusal is the answer to a scan that did not finish: its status, its
// code, and the message the client shows or keeps behind its details.
type scanRefusal struct {
	status  int
	code    scanRefusalCode
	message string
}

// refuseScan answers a scan that did not finish. The code reaches the client
// in the error envelope and the request log through writeAPIError.
func refuseScan(w http.ResponseWriter, refusal scanRefusal) {
	writeAPIError(w, refusal.status, refusal.message, refusal.code.String())
}

// failedScan is a scan that could not be prepared or run for a reason no other
// code names, such as a custom pattern that does not compile. Its message keeps
// the actionable cause.
func failedScan(status int, message string) scanRefusal {
	return scanRefusal{status: status, code: scanRefusalFailed, message: message}
}

// scanRefusalFor names why preparing or running the review scan failed. A
// request whose context has ended is a canceled scan, whatever error the pass
// it stopped in returned. A refusal the publication policy typed keeps its
// reason; anything else is a failed scan with its own message.
func scanRefusalFor(ctx context.Context, err error) scanRefusal {
	if ctx.Err() != nil {
		return scanRefusal{status: statusClientClosedRequest, code: scanRefusalCanceled, message: "the scan stopped because its client left; nothing was sent"}
	}
	if errors.Is(err, store.ErrSessionNotFound) {
		return scanRefusal{status: http.StatusNotFound, code: scanRefusalSessionNotFound, message: err.Error()}
	}
	// The size refusal carries the sizes the line names. It is read first, so
	// the line never depends on how the refusal was wrapped.
	var tooLarge *push.TooLargeToPublishError
	if errors.As(err, &tooLarge) {
		return scanRefusal{status: http.StatusUnprocessableEntity, code: scanRefusalTooLarge, message: tooLargeToPublishLine(tooLarge.DocumentBytes, tooLarge.CapBytes)}
	}
	if reason, ok := push.NotReadyReasonOf(err); ok {
		// Keyed on the reason, as the push plan keys its verdicts
		// (cmd/peasant/cmd_push_selection.go).
		switch reason {
		case push.NotReadyTooLargeToPublish:
			// Push raises it with its sizes, read above. Without them it is
			// still too large, never a re-index; with no words, the client's
			// own line stands.
			return scanRefusal{status: http.StatusUnprocessableEntity, code: scanRefusalTooLarge}
		case push.NotReadyNoModelReply:
			return scanRefusal{status: http.StatusUnprocessableEntity, code: scanRefusalNoModelReply, message: err.Error()}
		default:
			// A capture that needs ingest, a newer attempt kept beside the
			// last-good one, and any reason push adds later: re-indexing this
			// session is the action the popup offers. The push plan offers the
			// same re-index, and for a kept attempt also --last-good, which the
			// popup does not.
			return scanRefusal{status: http.StatusUnprocessableEntity, code: scanRefusalNeedsReindex, message: err.Error()}
		}
	}
	// Stored evidence the strict publication reader refuses: re-indexing the
	// source writes it again. Both types name the owned field only, never
	// source bytes.
	var integrity *ingest.EvidenceIntegrityError
	var legacy *ingest.LegacyPositionUnavailableError
	if errors.As(err, &integrity) || errors.As(err, &legacy) {
		return scanRefusal{status: http.StatusUnprocessableEntity, code: scanRefusalNeedsReindex, message: err.Error()}
	}
	return failedScan(http.StatusInternalServerError, err.Error())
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
