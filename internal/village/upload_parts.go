package village

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/peasant-labs/schema"
	schemaroute "github.com/peasant-labs/schema/route"
)

// partsFromBytes is the size from which a publish goes in parts. Below it a
// lost connection costs little, and one request is quicker than three.
const partsFromBytes = 8 << 20

// dropUploadTimeout bounds telling Village to drop an upload that will not be
// finished. The publish has ended by then, so nobody should wait long for it.
const dropUploadTimeout = 5 * time.Second

var (
	// errPartsUnavailable is that this publish has to go as one request.
	errPartsUnavailable = errors.New("village does not take this publish in parts")
	// errUploadGone is an upload Village cannot finish: it expired, a part got
	// lost, or it was published and the answer never came.
	errUploadGone = errors.New("the upload cannot be finished")
)

// publishInParts sends the publish as an upload, so a lost connection costs one
// part. The upload is the metadata document followed by the transcript, cut into
// the part size Village chose, and nothing is published before the last request.
//
// An upload that turns out to be gone is started over once. When it is gone
// because Village published it, that is the question whether the transcript is
// there with this content: Village knows the operation by its fingerprint, writes
// nothing and answers with the receipt it holds. No read serves that receipt.
// When the question gets no answer either, the publish ends unsettled.
func (c *VillageClient) publishInParts(ctx context.Context, metadata, transcript []byte, asked *publishAsk) (schema.AuthoritativePublishResponse, int, error) {
	documents := append(metadata[:len(metadata):len(metadata)], transcript...)
	receipt, status, err := c.publishUpload(ctx, documents, len(metadata), asked)
	if errors.Is(err, errUploadGone) {
		receipt, status, err = c.publishUpload(ctx, documents, len(metadata), asked)
	}
	return receipt, status, err
}

// publishUpload starts one upload, sends its parts and completes it. An upload it
// does not finish is dropped, so Village does not keep the parts until they
// expire.
func (c *VillageClient) publishUpload(ctx context.Context, documents []byte, metadataBytes int, asked *publishAsk) (receipt schema.AuthoritativePublishResponse, status int, err error) {
	upload, status, err := c.startUpload(ctx, schema.VillageTranscriptUploadRequest{MetadataBytes: int64(metadataBytes), TranscriptBytes: int64(len(documents) - metadataBytes)})
	if err != nil {
		return receipt, status, err
	}
	defer func() {
		// A 404 already says that Village holds nothing for this upload.
		if err != nil && status != http.StatusNotFound {
			c.dropUpload(ctx, upload.UploadID)
		}
	}()
	total := int64(len(documents))
	progress := uploadProgressFrom(ctx)
	if err := progress.UploadStarts(total, upload.PartBytes); err != nil {
		return receipt, 0, err
	}
	for number, before := 1, int64(0); before < total; number, before = number+1, before+upload.PartBytes {
		part := documents[before:min(before+upload.PartBytes, total)]
		if status, err := c.putPart(ctx, upload.UploadID, number, part, before); err != nil {
			return receipt, status, uploadError(status, err)
		}
	}
	receipt, status, err = c.completeUpload(ctx, upload.UploadID, total, asked)
	return receipt, status, uploadError(status, err)
}

// uploadError marks the answers that mean the upload cannot be finished.
func uploadError(status int, err error) error {
	if err != nil && (status == http.StatusNotFound || status == http.StatusPreconditionFailed) {
		return fmt.Errorf("%w: %w", errUploadGone, err)
	}
	return err
}

func (c *VillageClient) startUpload(ctx context.Context, sizes schema.VillageTranscriptUploadRequest) (schema.VillageTranscriptUpload, int, error) {
	body, err := json.Marshal(sizes)
	if err != nil {
		return schema.VillageTranscriptUpload{}, 0, fmt.Errorf("authoritative publish: encode upload start: %w", err)
	}
	route := schemaroute.VillageStartTranscriptUpload
	upload, status, err := sendWithRetries(ctx, c, 0, func() (schema.VillageTranscriptUpload, int, attemptOutcome, error) {
		var upload schema.VillageTranscriptUpload
		req, err := http.NewRequestWithContext(ctx, route.Method().String(), c.baseURL+route.Pattern(), bytes.NewReader(body))
		if err != nil {
			return upload, 0, attemptOutcome{}, fmt.Errorf("authoritative publish: create HTTP request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		raw, status, outcome, err := c.sendPublish(req, nil, http.StatusCreated)
		switch status {
		case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
			// A Village that takes parts never gives these answers here.
			c.wholeOnly.Store(true)
			return upload, status, attemptOutcome{}, errPartsUnavailable
		case http.StatusTooManyRequests:
			// The account has too many unfinished uploads. One request needs none.
			return upload, status, attemptOutcome{}, errPartsUnavailable
		}
		if err != nil {
			return upload, status, outcome, err
		}
		if err := json.Unmarshal(raw, &upload); err != nil {
			return upload, status, attemptOutcome{}, fmt.Errorf("authoritative publish: read the started upload: %w", err)
		}
		return upload, status, attemptOutcome{}, upload.Validate()
	})
	return upload, status, err
}

func (c *VillageClient) putPart(ctx context.Context, id schema.VillageUUID, number int, part []byte, before int64) (int, error) {
	path, err := schemaroute.VillagePutTranscriptUploadPartPath(string(id), number)
	if err != nil {
		return 0, fmt.Errorf("authoritative publish: %w", err)
	}
	_, status, err := sendWithRetries(ctx, c, before, func() ([]byte, int, attemptOutcome, error) {
		req, err := http.NewRequestWithContext(ctx, schemaroute.VillagePutTranscriptUploadPart.Method().String(), c.baseURL+path, nil)
		if err != nil {
			return nil, 0, attemptOutcome{}, fmt.Errorf("authoritative publish: create HTTP request: %w", err)
		}
		req.Header.Set("Content-Type", "application/octet-stream")
		upload, err := followPart(req, part, before)
		if err != nil {
			return nil, 0, attemptOutcome{}, err
		}
		return c.sendPublish(req, upload, http.StatusNoContent)
	})
	return status, err
}

func (c *VillageClient) completeUpload(ctx context.Context, id schema.VillageUUID, total int64, asked *publishAsk) (schema.AuthoritativePublishResponse, int, error) {
	path, err := schemaroute.VillageCompleteTranscriptUploadPath(string(id))
	if err != nil {
		return schema.AuthoritativePublishResponse{}, 0, fmt.Errorf("authoritative publish: %w", err)
	}
	send := func() (schema.AuthoritativePublishResponse, int, attemptOutcome, error) {
		if err := uploadProgressFrom(ctx).UploadPublishes(); err != nil {
			return schema.AuthoritativePublishResponse{}, 0, attemptOutcome{}, err
		}
		req, err := http.NewRequestWithContext(traceContext(ctx), schemaroute.VillageCompleteTranscriptUpload.Method().String(), c.baseURL+path, nil)
		if err != nil {
			return schema.AuthoritativePublishResponse{}, 0, attemptOutcome{}, fmt.Errorf("authoritative publish: create HTTP request: %w", err)
		}
		asked.sent.Store(true)
		return c.sendForReceipt(req, nil)
	}
	return sendWithRetries(ctx, c, total, func() (schema.AuthoritativePublishResponse, int, attemptOutcome, error) {
		return asked.try(send)
	})
}

// dropUpload tells Village to drop an upload. It runs also after the publish was
// stopped. A failure is not reported: the parts are not a transcript, nobody can
// read them, and they expire.
func (c *VillageClient) dropUpload(ctx context.Context, id schema.VillageUUID) {
	path, err := schemaroute.VillageCancelTranscriptUploadPath(string(id))
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dropUploadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, schemaroute.VillageCancelTranscriptUpload.Method().String(), c.baseURL+path, nil)
	if err != nil {
		return
	}
	_, _, _, _ = c.sendPublish(req, nil, http.StatusNoContent)
}
