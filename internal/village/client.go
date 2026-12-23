// Package village implements the peasant↔village HTTP client (both push and pull
// directions) plus the version-negotiation helpers shared by the push and pull
// pipelines. The client lives here — rather than in internal/push — so the pull
// pipeline (internal/pull) can depend on it without inverting the dependency
// (pull -> push).
package village

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"sync/atomic"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/perf"
	"github.com/peasant-labs/schema"
)

// traceContext attaches the perf upload-timing httptrace hooks to ctx when (and
// only when) the caller threaded an UploadTrace onto it (i.e. --timing is on).
// When timing is off the context is returned unchanged, so an un-timed request
// pays no instrumentation cost. This is the single client-side seam for the
// connection-setup / server-processing split.
func traceContext(ctx context.Context) context.Context {
	if trace := perf.UploadTraceFromContext(ctx); trace != nil {
		return httptrace.WithClientTrace(ctx, trace.ClientTrace())
	}
	return ctx
}

// DefaultPoolSize is the default connection-pool size for a VillageClient built
// without an injected *http.Client. It mirrors push.DefaultConcurrency (the
// default upload parallelism) — the same value is the right default pool size —
// but is owned here so the client has no dependency on the push pipeline.
const DefaultPoolSize = 5

// publishEndpoint is the village API path for transcript uploads.
const publishEndpoint = "/api/v1/transcripts/publish"

const transcriptEndpoint = "/api/v1/transcripts/"

type PublicationStage string

const (
	PublicationStagePublishDecode PublicationStage = "publish-response-decode"
	PublicationStageOwnerDecode   PublicationStage = "owner-update-response-decode"
)

type PublicationError struct {
	Stage      PublicationStage
	StatusCode int
	Err        error
}

func (e *PublicationError) Error() string {
	return fmt.Sprintf("publication failed at %s after HTTP %d; no local applied state was changed and retry remains targeted to this session; fix the peasant online deployment or response contract, then retry: %v", e.Stage, e.StatusCode, e.Err)
}
func (e *PublicationError) Unwrap() error { return e.Err }

// annotationsEndpoint is the village API path for annotation uploads.
const annotationsEndpoint = "/api/v1/annotations"

// schemaVersionEndpoint is the village API path for querying supported schema versions.
const schemaVersionEndpoint = "/api/v1/schema/version"

// annotationManifestEndpoint is the village API path for the owner's annotation
// content-hash manifest, which is the server-authoritative skip-gate source.
const annotationManifestEndpoint = "/api/v1/annotations/manifest"

// promptRequestsEndpoint is the village API path for the caller's waiting
// prompt requests: pull requests the caller authored whose prompt attachment is
// still waiting for transcripts from their machine.
const promptRequestsEndpoint = "/api/v1/users/me/prompt-requests"

// VillageClient uploads legacy and authoritative transcript requests to the
// Peasant village via multipart/form-data POST.
type VillageClient struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
	// beforeRequest is set before the client is used and called immediately
	// before every push-side HTTP attempt. The push CLI uses it to distinguish
	// failures that happened wholly locally from runs that may have reached the village.
	beforeRequest func()
	// retry bounds the re-sends of a publish after a transient failure.
	retry RetryPolicy
	// wholeOnly is that this Village does not take a publish in parts. It is
	// learned from the first large publish and spares the next ones the question.
	wholeOnly atomic.Bool
	// pullEnvelope is the pull envelope version NegotiatePull (or the caller
	// through SetPullEnvelope) settled for this client; the pull GETs decode
	// exactly that envelope. Nil means not negotiated.
	pullEnvelope atomic.Pointer[schema.PushContractVersion]
}

// NewVillageClient creates a VillageClient targeting the given base URL with the
// provided API key. If httpClient is nil, a client backed by a shared pooled
// transport sized to DefaultPoolSize is built (see NewPooledHTTPClient); pass
// a non-nil httpClient to inject one (tests) or to SHARE one, which is what the
// CLI does: the waiting-request lookup and the upload are handed the same
// pooled client, so a hook-triggered push opens one set of connections.
func NewVillageClient(baseURL, apiKey string, httpClient *http.Client) *VillageClient {
	if httpClient == nil {
		httpClient = newPooledHTTPClient(baseURL, DefaultPoolSize)
	}
	return &VillageClient{
		baseURL:    baseURL,
		apiKey:     apiKey,
		httpClient: httpClient,
		retry:      DefaultRetryPolicy(),
	}
}

// NewPooledHTTPClient builds the pooled HTTP client the CLI shares between the
// waiting-request lookup and the upload: MaxIdleConnsPerHost and
// MaxConnsPerHost both equal poolSize, so reruns reuse pooled connections (no
// fresh TLS handshake per upload) and in-flight uploads are not throttled below
// the requested parallelism. The caller chooses poolSize — the CLI passes the
// concurrency a push resolves to when nothing overrides it — and passes the
// result to NewVillageClient.
func NewPooledHTTPClient(baseURL string, poolSize int) *http.Client {
	return newPooledHTTPClient(baseURL, poolSize)
}

// SetRequestObserver registers a callback invoked immediately before each
// push-side HTTP attempt. It must be configured before the client is used
// concurrently.
func (c *VillageClient) SetRequestObserver(observer func()) {
	c.beforeRequest = observer
}

func (c *VillageClient) do(req *http.Request, operation clientOperation) (*http.Response, error) {
	if c.beforeRequest != nil {
		c.beforeRequest()
	}
	rec := perf.RecorderFromContext(req.Context())
	if !rec.Enabled() {
		return c.httpClient.Do(req)
	}
	// A private client copy preserves configured redirects, cookies and timeouts.
	// The wrapper observes each actual RoundTrip, including redirected requests,
	// without changing the shared client used concurrently by other sessions.
	client := *c.httpClient
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client.Transport = &profileTransport{base: transport, rec: rec, operation: operation}
	return client.Do(req)
}

// newPooledHTTPClient builds an *http.Client backed by ONE shared *http.Transport
// MaxIdleConnsPerHost = MaxConnsPerHost = concurrency (floored at
// 1), ForceAttemptHTTP2 for multiplexing, and — preserved from the original
// behaviour — TLS verification skipped only when the village is on localhost (for
// local dev against a self-signed cert). It has no whole-exchange timeout:
// dial, TLS handshake and response headers each have their own deadline, and a
// request or response body is cancelled only when it stops making progress
// for TransferIdleTimeout.
func newPooledHTTPClient(baseURL string, concurrency int) *http.Client {
	concurrency = max(concurrency, 1)
	transport := &http.Transport{
		MaxIdleConns:          concurrency,
		MaxIdleConnsPerHost:   concurrency,
		MaxConnsPerHost:       concurrency,
		ForceAttemptHTTP2:     true,
		DialContext:           (&net.Dialer{Timeout: DialTimeout, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   TLSHandshakeTimeout,
		ResponseHeaderTimeout: ResponseHeaderTimeout,
	}
	// For local development, allow insecure TLS if the village is on localhost.
	if u, err := url.Parse(baseURL); err == nil {
		if u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" {
			transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
		}
	}
	return &http.Client{Transport: &stallTransport{base: transport, idle: TransferIdleTimeout}}
}

// Publish uploads metadataJSON and transcriptBody to the village.
//
// It builds a multipart/form-data request with two parts:
//   - "metadata": the JSON payload as a plain text field
//   - "transcript_file": the binary transcript body with the given filename
//
// Returns the server's PublishResult, the HTTP status code, and any error.
// A non-2xx status code causes an error.
func (c *VillageClient) Publish(
	ctx context.Context,
	metadataJSON []byte,
	transcriptBody io.Reader,
	filename string,
) (*ingest.PublishResult, int, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	// Part 1: metadata JSON as a plain field.
	metaWriter, err := mw.CreateFormField("metadata")
	if err != nil {
		return nil, 0, fmt.Errorf("create metadata field: %w", err)
	}
	if _, err := metaWriter.Write(metadataJSON); err != nil {
		return nil, 0, fmt.Errorf("write metadata field: %w", err)
	}

	// Part 2: transcript file as a binary file upload.
	fileWriter, err := mw.CreateFormFile("transcript_file", filename)
	if err != nil {
		return nil, 0, fmt.Errorf("create transcript_file field: %w", err)
	}
	if _, err := io.Copy(fileWriter, transcriptBody); err != nil {
		return nil, 0, fmt.Errorf("write transcript_file field: %w", err)
	}

	if err := mw.Close(); err != nil {
		return nil, 0, fmt.Errorf("close multipart writer: %w", err)
	}

	endpoint := c.baseURL + publishEndpoint
	req, err := http.NewRequestWithContext(traceContext(ctx), http.MethodPost, endpoint, &body)
	if err != nil {
		return nil, 0, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.do(req, operationPublish)
	if err != nil {
		return nil, 0, fmt.Errorf("execute request: %w", err)
	}
	defer resp.Body.Close()

	statusCode := resp.StatusCode

	if statusCode != http.StatusOK && statusCode != http.StatusCreated {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, statusCode, fmt.Errorf("peasant online returned %d: %s", statusCode, string(respBody))
	}

	var result ingest.PublishResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		// Non-fatal: server did not return a parseable body.
		profileResponseFailure(ctx, operationPublish)
		// Return the status code but no result.
		return nil, statusCode, nil
	}

	return &result, statusCode, nil
}

// PublishAuthoritative uploads a successor publication request and accepts only
// a complete, schema-validated terminal receipt. A 2xx response with missing,
// duplicate, unknown, or inconsistent fields is an error, not success. A large
// publish goes in parts when Village takes them (publishInParts), and as one
// request otherwise.
func (c *VillageClient) PublishAuthoritative(ctx context.Context, request schema.AuthoritativePublishRequest, transcriptBody io.Reader, filename string) (schema.AuthoritativePublishResponse, int, error) {
	metadataJSON, err := json.Marshal(request)
	if err != nil {
		return schema.AuthoritativePublishResponse{}, 0, fmt.Errorf("authoritative publish: encode schema request before transport: %w", err)
	}
	if _, err = schema.DecodeAuthoritativePublishMetadataRaw(metadataJSON); err != nil {
		return schema.AuthoritativePublishResponse{}, 0, fmt.Errorf("authoritative publish: validate schema request before transport: %w", err)
	}
	transcript, err := io.ReadAll(transcriptBody)
	if err != nil {
		return schema.AuthoritativePublishResponse{}, 0, fmt.Errorf("authoritative publish: read transcript: %w", err)
	}
	var asked publishAsk
	if len(metadataJSON)+len(transcript) >= partsFromBytes && !c.wholeOnly.Load() {
		receipt, status, err := c.publishInParts(ctx, metadataJSON, transcript, &asked)
		if !errors.Is(err, errPartsUnavailable) {
			return receipt, status, asked.failure(err)
		}
	}
	receipt, status, err := c.publishWhole(ctx, metadataJSON, transcript, filename, &asked)
	return receipt, status, asked.failure(err)
}

// publishAsk follows, over all tries of one publish, whether Village may have
// published without this computer learning of it.
type publishAsk struct {
	// sent is that the current try let go of what makes Village publish. The
	// transport reads the body on its own goroutine.
	sent atomic.Bool
	// unsettled is that such a try ended without an answer that settles it.
	unsettled bool
}

// try runs one try. A 4xx says that Village did not publish; a lost answer, a 5xx
// and an answer that cannot be read leave it open.
func (a *publishAsk) try(send func() (schema.AuthoritativePublishResponse, int, attemptOutcome, error)) (schema.AuthoritativePublishResponse, int, attemptOutcome, error) {
	a.sent.Store(false)
	receipt, status, outcome, err := send()
	if err != nil && a.sent.Load() && (status < 400 || status >= 500) {
		a.unsettled = true
	}
	return receipt, status, outcome, err
}

func (a *publishAsk) failure(err error) error {
	if err == nil || !a.unsettled {
		return err
	}
	return &unsettledPublishError{err}
}

// unsettledPublishError is a failed publish that Village may have done anyway.
type unsettledPublishError struct{ error }

func (e *unsettledPublishError) Unwrap() error { return e.error }

// PublishUnsettled reports whether Village may hold the content of a publish that
// failed with err, because a try sent all of it and got no answer that settles it.
func PublishUnsettled(err error) bool {
	var unsettled *unsettledPublishError
	return errors.As(err, &unsettled)
}

// publishWhole sends the publish as one multipart request.
func (c *VillageClient) publishWhole(ctx context.Context, metadataJSON, transcript []byte, filename string, asked *publishAsk) (schema.AuthoritativePublishResponse, int, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	metaWriter, err := mw.CreateFormField("metadata")
	if err != nil {
		return schema.AuthoritativePublishResponse{}, 0, fmt.Errorf("authoritative publish: create metadata part: %w", err)
	}
	if _, err = metaWriter.Write(metadataJSON); err != nil {
		return schema.AuthoritativePublishResponse{}, 0, fmt.Errorf("authoritative publish: write metadata part: %w", err)
	}
	fileWriter, err := mw.CreateFormFile("transcript_file", filename)
	if err != nil {
		return schema.AuthoritativePublishResponse{}, 0, fmt.Errorf("authoritative publish: create transcript part: %w", err)
	}
	if _, err = fileWriter.Write(transcript); err != nil {
		return schema.AuthoritativePublishResponse{}, 0, fmt.Errorf("authoritative publish: write transcript part: %w", err)
	}
	if err = mw.Close(); err != nil {
		return schema.AuthoritativePublishResponse{}, 0, fmt.Errorf("authoritative publish: finalize multipart request: %w", err)
	}
	payload, contentType := body.Bytes(), mw.FormDataContentType()
	send := func() (schema.AuthoritativePublishResponse, int, attemptOutcome, error) {
		req, err := http.NewRequestWithContext(traceContext(ctx), http.MethodPost, c.baseURL+publishEndpoint, nil)
		if err != nil {
			return schema.AuthoritativePublishResponse{}, 0, attemptOutcome{}, fmt.Errorf("authoritative publish: create HTTP request: %w", err)
		}
		req.Header.Set("Content-Type", contentType)
		upload, err := followWhole(req, payload, &asked.sent)
		if err != nil {
			return schema.AuthoritativePublishResponse{}, 0, attemptOutcome{}, err
		}
		return c.sendForReceipt(req, upload)
	}
	return sendWithRetries(ctx, c, 0, func() (schema.AuthoritativePublishResponse, int, attemptOutcome, error) {
		return asked.try(send)
	})
}

// sendWithRetries runs one request of a publish until it succeeds, fails for good
// or runs out of attempts. kept is how many bytes of the publish a failed try
// does not lose.
func sendWithRetries[T any](ctx context.Context, c *VillageClient, kept int64, send func() (T, int, attemptOutcome, error)) (T, int, error) {
	policy := c.retry
	for attempt := 1; ; attempt++ {
		answer, status, outcome, err := send()
		if err == nil || attempt >= max(policy.MaxAttempts, 1) || ctx.Err() != nil {
			return answer, status, retriedError(err, attempt)
		}
		wait, ok := policy.delay(attempt, outcome)
		if !ok {
			return answer, status, retriedError(err, attempt)
		}
		// A publish that was ended keeps the failure of the try that ran: it says
		// what is known about what Village holds.
		if uploadProgressFrom(ctx).UploadRests(kept) != nil {
			return answer, status, retriedError(err, attempt)
		}
		perf.RecorderFromContext(ctx).Count(perf.CounterPushHTTPRetries, 1, perf.UnitRequests, perf.Attributes{perf.AttrOperation: string(operationPublish)})
		if sleepErr := policy.Sleep(ctx, wait); sleepErr != nil {
			return answer, status, retriedError(err, attempt)
		}
	}
}

func retriedError(err error, attempts int) error {
	if err == nil || attempts == 1 {
		return err
	}
	return fmt.Errorf("authoritative publish: gave up after %d attempts: %w", attempts, err)
}

// sendForReceipt sends the request that completes a publish and reads the
// receipt.
func (c *VillageClient) sendForReceipt(req *http.Request, upload *uploadFollower) (schema.AuthoritativePublishResponse, int, attemptOutcome, error) {
	raw, status, outcome, err := c.sendPublish(req, upload, http.StatusOK, http.StatusCreated)
	if err != nil {
		return schema.AuthoritativePublishResponse{}, status, outcome, err
	}
	receipt, err := schema.DecodePublishResponse(raw)
	if err != nil {
		profileResponseFailure(req.Context(), operationPublish)
		return schema.AuthoritativePublishResponse{}, status, attemptOutcome{}, &PublicationError{Stage: PublicationStagePublishDecode, StatusCode: status, Err: fmt.Errorf("authoritative publish: peasant online returned malformed 2xx receipt: %w", err)}
	}
	return receipt, status, attemptOutcome{}, nil
}

// sendPublish sends one request of a publish and classifies its failure for the
// retry loop. upload is nil for a request without a body to follow.
func (c *VillageClient) sendPublish(req *http.Request, upload *uploadFollower, accept ...int) ([]byte, int, attemptOutcome, error) {
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	resp, err := c.do(req, operationPublish)
	if upload != nil {
		if refusal := upload.refused(); err != nil && refusal != nil {
			return nil, 0, attemptOutcome{}, refusal
		}
	}
	if err != nil {
		return nil, 0, attemptOutcome{retryable: retryableTransportError(err)}, fmt.Errorf("authoritative publish: execute HTTP request: %w", err)
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if readErr != nil {
		profileResponseFailure(req.Context(), operationPublish)
		return nil, resp.StatusCode, attemptOutcome{retryable: retryableTransportError(readErr)}, fmt.Errorf("authoritative publish: read terminal response: %w", readErr)
	}
	if !slices.Contains(accept, resp.StatusCode) {
		outcome := attemptOutcome{retryable: retryableStatus(resp.StatusCode)}
		outcome.retryAfter, outcome.hasRetryAfter = parseRetryAfter(resp.Header, c.retry.Now())
		return nil, resp.StatusCode, outcome, fmt.Errorf("authoritative publish: peasant online returned %d: %s", resp.StatusCode, string(raw))
	}
	return raw, resp.StatusCode, attemptOutcome{}, nil
}

// UpdateOwner applies an owner PATCH and accepts only the complete authoritative response.
func (c *VillageClient) UpdateOwner(ctx context.Context, id schema.TranscriptID, request schema.OwnerTranscriptUpdateRequest) (schema.OwnerTranscriptUpdateResponse, int, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return schema.OwnerTranscriptUpdateResponse{}, 0, fmt.Errorf("owner update: encode schema request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPatch, c.baseURL+transcriptEndpoint+url.PathEscape(id.String()), bytes.NewReader(body))
	if err != nil {
		return schema.OwnerTranscriptUpdateResponse{}, 0, fmt.Errorf("owner update: create HTTP request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	resp, err := c.do(httpReq, operationVisibility)
	if err != nil {
		return schema.OwnerTranscriptUpdateResponse{}, 0, fmt.Errorf("owner update: execute HTTP request: %w", err)
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		profileResponseFailure(ctx, operationVisibility)
		return schema.OwnerTranscriptUpdateResponse{}, resp.StatusCode, fmt.Errorf("owner update: read terminal response: %w", readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return schema.OwnerTranscriptUpdateResponse{}, resp.StatusCode, fmt.Errorf("owner update: peasant online returned %d: %s", resp.StatusCode, string(raw))
	}
	var result schema.OwnerTranscriptUpdateResponse
	if err = json.Unmarshal(raw, &result); err != nil {
		profileResponseFailure(ctx, operationVisibility)
		return schema.OwnerTranscriptUpdateResponse{}, resp.StatusCode, &PublicationError{Stage: PublicationStageOwnerDecode, StatusCode: resp.StatusCode, Err: fmt.Errorf("owner update: peasant online returned malformed 2xx response: %w", err)}
	}
	return result, resp.StatusCode, nil
}

// UploadAnnotations sends an AnnotationPushRequest to the village and returns
// the server's AnnotationPushResponse and HTTP status code.
// A non-2xx status code causes an error.
func (c *VillageClient) UploadAnnotations(
	ctx context.Context,
	req schema.AnnotationPushRequest,
) (*schema.AnnotationPushResponse, int, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, 0, fmt.Errorf("marshal annotation push request: %w", err)
	}
	if err := schema.ValidateAnnotationPushRequest(body); err != nil {
		return nil, 0, fmt.Errorf("validate annotation push request against the published schema before transmission: %w", err)
	}

	endpoint := c.baseURL + annotationsEndpoint
	httpReq, err := http.NewRequestWithContext(traceContext(ctx), http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, 0, fmt.Errorf("create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.do(httpReq, operationAnnotations)
	if err != nil {
		return nil, 0, fmt.Errorf("execute request: %w", err)
	}
	defer resp.Body.Close()

	statusCode := resp.StatusCode

	if statusCode != http.StatusOK && statusCode != http.StatusCreated {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, statusCode, fmt.Errorf("peasant online returned %d: %s", statusCode, string(respBody))
	}

	var result schema.AnnotationPushResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		profileResponseFailure(ctx, operationAnnotations)
		// Non-fatal: server did not return a parseable body.
		return nil, statusCode, nil
	}

	return &result, statusCode, nil
}

// GetSchemaVersion queries the village for the current annotation schema version
// and returns the response. A non-2xx status code causes an error.
func (c *VillageClient) GetSchemaVersion(ctx context.Context) (*schema.SchemaVersionResponse, int, error) {
	return c.getSchemaVersion(ctx, operationNegotiate)
}

// getSchemaVersion is GetSchemaVersion with the profiled operation named by the
// caller, so the pull preflight can record under the pull negotiate stage while
// the push preflight keeps its own.
func (c *VillageClient) getSchemaVersion(ctx context.Context, operation clientOperation) (*schema.SchemaVersionResponse, int, error) {
	endpoint := c.baseURL + schemaVersionEndpoint
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("create request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.do(httpReq, operation)
	if err != nil {
		return nil, 0, fmt.Errorf("execute request: %w", err)
	}
	defer resp.Body.Close()

	statusCode := resp.StatusCode

	if statusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, statusCode, fmt.Errorf("peasant online returned %d: %s", statusCode, string(respBody))
	}

	var result schema.SchemaVersionResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		profileResponseFailure(ctx, operation)
		return nil, statusCode, fmt.Errorf("decode schema version response: %w", err)
	}

	return &result, statusCode, nil
}

// GetAnnotationManifest fetches the owner's annotation content-hash manifest from
// the village - the set of annotation hashes the server already
// holds, used as the server-authoritative skip-gate. It mirrors GetSchemaVersion:
// an authed GET, returning the decoded response, the HTTP status code, and any
// error. A non-2xx status (including a 404 from a village predating the endpoint)
// returns an error WITH the status code so the caller can fail safe (push all);
// a transport error returns status 0. The caller MUST treat any error as
// "manifest unavailable ⇒ push everything", never as "skip everything".
func (c *VillageClient) GetAnnotationManifest(ctx context.Context) (*schema.AnnotationManifestResponse, int, error) {
	endpoint := c.baseURL + annotationManifestEndpoint
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("create request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.do(httpReq, operationAnnotationManifest)
	if err != nil {
		return nil, 0, fmt.Errorf("execute request: %w", err)
	}
	defer resp.Body.Close()

	statusCode := resp.StatusCode

	if statusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, statusCode, fmt.Errorf("peasant online returned %d: %s", statusCode, string(respBody))
	}

	var result schema.AnnotationManifestResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		profileResponseFailure(ctx, operationAnnotationManifest)
		return nil, statusCode, fmt.Errorf("decode annotation manifest response: %w", err)
	}

	return &result, statusCode, nil
}

// GetPromptRequests fetches the caller's waiting prompt requests: the pull
// requests they authored whose prompt attachment is still waiting for
// transcripts from this machine. It returns the decoded response, the HTTP
// status code, and any error.
//
// It is a read, and it is never a precondition for a push. The caller reports
// what it returns and otherwise proceeds exactly as if the lookup had not
// happened, on every outcome.
//
// It deliberately does NOT go through c.do. This lookup is not a stage of the
// push pipeline: profiling it as one would put a convenience read inside the
// upload's timing, and counting it as a push-side HTTP attempt would tell the
// run's request observer that a push reached the village when the lookup — which
// cannot affect the push — was all that did. It goes through the shared client
// the way the pull side's reads do. The cost is that this one request is absent
// from --timing and --profile-output.
func (c *VillageClient) GetPromptRequests(ctx context.Context) (*schema.VillagePromptRequestsResponse, int, error) {
	endpoint := c.baseURL + promptRequestsEndpoint
	httpReq, err := c.newAuthedGet(ctx, endpoint)
	if err != nil {
		return nil, 0, fmt.Errorf("create prompt requests request: %w", err)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, 0, fmt.Errorf("execute prompt requests request: %w", err)
	}
	defer resp.Body.Close()

	statusCode := resp.StatusCode

	if statusCode != http.StatusOK {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, statusCode, fmt.Errorf("peasant online returned %d: %s", statusCode, string(respBody))
	}

	var result schema.VillagePromptRequestsResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, statusCode, fmt.Errorf("decode prompt requests response: %w", err)
	}

	return &result, statusCode, nil
}
