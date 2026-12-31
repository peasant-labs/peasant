package village

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/schema"
)

// --- Pull surface endpoints ---

// pullTranscriptsEndpoint lists pullable transcripts (own + group-shared).
const pullTranscriptsEndpoint = "/api/v1/pull/transcripts"

// pullTranscriptPath returns the metadata endpoint for a single transcript.
func pullTranscriptPath(id schema.TranscriptID) string {
	return pullTranscriptsEndpoint + "/" + id.String()
}

// pullTranscriptContentPath returns the blob-content endpoint for a transcript.
func pullTranscriptContentPath(id schema.TranscriptID) string {
	return pullTranscriptPath(id) + "/content"
}

// pullTranscriptAnnotationsPath returns the annotations endpoint for a transcript.
func pullTranscriptAnnotationsPath(id schema.TranscriptID) string {
	return pullTranscriptPath(id) + "/annotations"
}

// ErrNotModified is returned by GetPullTranscriptContent when the server answers
// a conditional GET (If-None-Match: <served-blob hash>) with 304 Not Modified —
// i.e. the locally-pulled blob is already current. Callers compare against it
// with errors.Is and treat it as "up-to-date, skip re-download", NEVER as a
// failure. It is a SENTINEL (no stack), distinct from any transport error.
var ErrNotModified = errors.New("village pull content not modified (304): the locally pulled blob matches the served-blob hash")

// ErrPullNotFound is wrapped (via %w) into the actionable 404 message returned by
// the pull GETs when a transcript is not pullable for the requesting account
// (does not exist, or is neither owned-by nor group-shared-with the requester;
// public transcripts are not pullable — no existence leak, 404-not-403). Callers
// classify with errors.Is; the pull pipeline maps it to PullStatus "not-found".
var ErrPullNotFound = errors.New("village pull transcript not found (404): not pullable for this account")

// ErrPullContractIncompatible is wrapped (via %w) into the actionable
// negotiation-failure messages returned by NegotiatePull when the village's
// advertised pull window is MISSING (village too old) or this CLI's pull-contract
// version falls OUTSIDE the advertised window, and into the pull GETs' errors
// when the village refuses the requested pull contract (406) or serves an
// envelope this CLI does not read. Callers classify with errors.Is; the pull
// pipeline maps it to PullStatus "contract-error".
var ErrPullContractIncompatible = errors.New("village pull contract incompatible: peasant online's pull window is absent or excludes this CLI's pull-contract version")

// --- Pull-window negotiation (stricter than push) ---
//
// The pull surface negotiates against the village's advertised pull window
// [MinPullContractVersion, PullContractVersion]. Unlike push (which fails OPEN
// when the village advertises no window), pull fails closed: a
// village that advertises no pull window is too old to serve the pull surface at
// all, so the CLI aborts with an actionable error rather than guessing.

// villageTooOldForPullError is the actionable error returned when the village
// advertises no pull window (older village predating the pull surface). It is the
// deliberate asymmetry vs push's fail-open back-compat. The
// villageURL locates WHICH village is too old (relevant for multi-village users).
// Wraps ErrPullContractIncompatible so callers can classify with errors.Is.
func villageTooOldForPullError(villageURL string) error {
	return fmt.Errorf(
		"peasant pull aborted: peasant online does not advertise a pull contract\n"+
			"  what: GET /api/v1/schema/version returned no pull window (pullContractVersion/minPullContractVersion absent)\n"+
			"  why:  this peasant online server predates the transcript pull surface\n"+
			"  where: pull-contract preflight (peasant online %s)\n"+
			"  fix:  the pull surface requires an updated peasant online server; retry once peasant online has been upgraded (no CLI change is needed)\n"+
			"  (%w)",
		villageURL, ErrPullContractIncompatible)
}

// pullContractError is the actionable error returned when the village DOES
// advertise a pull window but the envelope it serves lies outside this CLI's
// pull window
// [defaults.MinPullContractVersion, defaults.PullContractVersion]. Wraps
// ErrPullContractIncompatible so callers can classify with errors.Is.
func pullContractError(cliMin, cliCurrent, min, current schema.PushContractVersion) error {
	served := current
	if served == "" {
		served = "unknown"
	}
	return fmt.Errorf(
		"peasant pull aborted: this CLI's pull-contract window [v%s, v%s] does not include the envelope peasant online serves (window [v%s, v%s])\n"+
			"  what: peasant online serves the %s pull envelope and this CLI does not read it\n"+
			"  why:  the pull-envelope shapes (PullTranscriptInfo/PullListResponse/PullAnnotation) differ across contract versions\n"+
			"  where: pull-contract preflight\n"+
			"  fix:  pin/upgrade the peasant CLI to a release whose pull-contract window includes v%s, then re-run the pull\n"+
			"  (%w)",
		cliMin, cliCurrent, min, current, served, served, ErrPullContractIncompatible)
}

// NegotiatePull preflights the village schema-version endpoint and verifies the
// village's advertised pull window is present and that the envelope it serves
// (its advertised current version) lies inside this CLI's pull window
// [defaults.MinPullContractVersion, defaults.PullContractVersion]. It returns
// that envelope version to proceed, or an actionable error that aborts the
// pull. Stricter than
// the push negotiate(): a MISSING window is a hard error
// (villageTooOldForPullError), not a fail-open passthrough.
//
// The pull GETs ask for this CLI's newest envelope in the
// schema.PullContractHeader request header. A village that advertises
// pullContractMaxVersion serves the highest envelope it supports at or below
// that; an older village ignores the header and serves its advertised current
// envelope. The negotiated version is the envelope expected, and it is recorded
// in the pull manifest. Each pull response names the envelope it carries in the
// same header and is decoded as exactly that envelope; a response without the
// header is decoded as the negotiated one. At 0.3.0 and later a row carrying
// only the 0.2.0 account strings is refused.
//
// This is the explicit NEGOTIATE stage of the pull pipeline
// (RESOLVE → AUTH-CHECK → NEGOTIATE → FETCH-META → …). The pipeline calls it
// EXACTLY ONCE per command, mirroring how push splits negotiate() from the
// client; the four pull GETs are pure data calls that do NOT re-preflight. This
// avoids the 3×/N+1 redundant /schema/version round-trips a per-GET preflight
// would incur, and removes the consistency window where the outcome could flip
// mid-pull. Contract-incompatible outcomes
// wrap ErrPullContractIncompatible (classify with errors.Is).
func (c *VillageClient) NegotiatePull(ctx context.Context) (schema.PushContractVersion, error) {
	cliMin, cliCurrent := defaults.MinPullContractVersion, defaults.PullContractVersion

	// The preflight records under the pull negotiate stage when a pull command's
	// recorder is active; the shared GetSchemaVersion keeps its push stage.
	resp, _, err := c.getSchemaVersion(ctx, operationPullNegotiate)
	if err != nil {
		return "", fmt.Errorf(
			"peasant pull aborted: pull-contract preflight failed\n"+
				"  what: GET /api/v1/schema/version could not be reached or decoded\n"+
				"  why:  %v\n"+
				"  where: pull-contract preflight (peasant online %s)\n"+
				"  fix:  verify the peasant online URL and your network/credentials, then re-run the pull",
			err, c.baseURL)
	}
	if resp == nil {
		return "", villageTooOldForPullError(c.baseURL)
	}

	min := resp.MinPullContractVersion
	current := resp.PullContractVersion
	max := resp.MaxPullContractVersion
	if min == "" && current == "" {
		return "", villageTooOldForPullError(c.baseURL)
	}
	envelope, ok := NegotiatePullWindow(cliMin, cliCurrent, min, current, max)
	if !ok {
		newest := current
		if max != "" {
			newest = max
		}
		return "", pullContractError(cliMin, cliCurrent, min, newest)
	}
	c.SetPullEnvelope(envelope)
	return envelope, nil
}

// --- Pull GET methods consumed by the pull pipeline through a narrow interface ---
//
// These are PURE data calls: each issues exactly one authed GET against the pull
// surface and does NOT preflight the pull window. The pipeline drives
// the explicit NEGOTIATE stage via NegotiatePull(ctx) ONCE before the FETCH
// stages; `transcripts list` calls NegotiatePull once before
// ListPullableTranscripts. This keeps transport (client) separate from
// policy/stage orchestration (pipeline), matching the push split.

// PullListOptions controls one page read of the village's pullable listing.
type PullListOptions struct {
	// Page and Limit are the offset pagination pair. Limit is capped by the
	// village.
	Page  int
	Limit int
	// Collectives, when non-empty, narrows the listing to transcripts with an
	// approved share into any listed collective the requester is a member of. The
	// identifiers travel as one comma-separated parameter, the shape the village
	// declares. An empty slice lists every pullable transcript.
	Collectives []schema.VillageUUID
}

// pullSkipGatePath is the batch currency endpoint: a client POSTs the ids it
// already holds together with the hashes it holds for them, and the village
// answers, per id, whether the stored transcript and its annotations are still
// current.
const pullSkipGatePath = pullTranscriptsEndpoint + "/skip-gate"

// PullSkipGate asks the village which of the held transcripts are still current,
// in ONE request, so a bulk pull can skip what has not diverged instead of
// re-reading each transcript. Only the caller's held hashes travel, never
// content.
//
// A non-pullable id is ABSENT from the answer rather than answered (the
// village's leak-free withheld semantics), so a caller must read an absent id as
// "unanswered" and never as "current". A non-2xx status is returned as an
// actionable error; a caller that can proceed without the gate should treat any
// error here as "ask about nothing and pull everything".
//
// The caller runs NegotiatePull once before this call — it does not preflight the
// pull window.
func (c *VillageClient) PullSkipGate(ctx context.Context, request schema.PullSkipGateRequest) (*schema.PullSkipGateResponse, error) {
	resp, err := c.askSkipGate(ctx, request, operationPullSkipGate)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, pullStatusError("ask the pull skip-gate", pullSkipGatePath, resp)
	}

	var result schema.PullSkipGateResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode pull skip-gate response: %w", err)
	}
	return &result, nil
}

// askSkipGate sends one question to the skip-gate route and returns the raw
// answer, whose body the caller closes.
func (c *VillageClient) askSkipGate(ctx context.Context, request schema.PullSkipGateRequest, operation clientOperation) (*http.Response, error) {
	payload, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("encode pull skip-gate request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+pullSkipGatePath, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("create pull skip-gate request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	resp, err := c.do(req, operation)
	if err != nil {
		return nil, fmt.Errorf("execute pull skip-gate request: %w", err)
	}
	return resp, nil
}

// heldTranscriptsPerRequest bounds one question of HeldTranscripts.
const heldTranscriptsPerRequest = 1000

// HeldTranscripts reports which of the caller's own transcripts Village still
// holds. It is for transcripts this account published: the skip-gate answers
// for every transcript the caller owns, whoever can read it, and leaves out one
// it does not hold, so an id missing from a complete answer is gone. Thousands
// of transcripts take a few requests, never one each.
//
// Any other end is an error and says nothing about any transcript: no answer, a
// refusal, a Village without the route, or a 200 that is not this answer.
func (c *VillageClient) HeldTranscripts(ctx context.Context, ids []schema.TranscriptID) (map[schema.TranscriptID]bool, error) {
	const operation = "ask which transcripts are still online"
	held := make(map[schema.TranscriptID]bool, len(ids))
	for batch := range slices.Chunk(ids, heldTranscriptsPerRequest) {
		items := make([]schema.PullSkipGateItem, 0, len(batch))
		for _, id := range batch {
			// No hash is sent: only whether Village answers for the id counts.
			items = append(items, schema.PullSkipGateItem{TranscriptID: id})
		}
		resp, err := c.askSkipGate(ctx, schema.NewPullSkipGateRequest(items), operationHeldTranscripts)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", operation, err)
		}
		raw, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: read village's answer: %w", operation, err)
		}
		if resp.StatusCode != http.StatusOK {
			return nil, statusError(ctx, operation, pullSkipGatePath, resp.StatusCode, raw)
		}
		var answer schema.PullSkipGateResponse
		if err := json.Unmarshal(raw, &answer); err != nil {
			return nil, fmt.Errorf("%s: decode village's answer: %w", operation, err)
		}
		if answer.Results == nil {
			return nil, fmt.Errorf("%s: village's answer names no results", operation)
		}
		for _, result := range answer.Results {
			held[result.TranscriptID] = true
		}
	}
	return held, nil
}

// ListPullableTranscripts fetches one page of the village's pullable-transcript
// listing (own + group-shared; public excluded by the village's canPullTranscript
// policy). It issues an authed GET to /api/v1/pull/transcripts with offset
// pagination (page/limit query params), plus the optional collectives filter. A
// non-2xx status is returned as an actionable error. The caller is responsible
// for running NegotiatePull once before the FETCH stages — this method does NOT
// preflight the pull window.
func (c *VillageClient) ListPullableTranscripts(ctx context.Context, opts PullListOptions) (*schema.PullListResponse, error) {
	query := url.Values{}
	query.Set("page", strconv.Itoa(opts.Page))
	query.Set("limit", strconv.Itoa(opts.Limit))
	if len(opts.Collectives) > 0 {
		identifiers := make([]string, 0, len(opts.Collectives))
		for _, collective := range opts.Collectives {
			identifiers = append(identifiers, collective.String())
		}
		query.Set("collectives", strings.Join(identifiers, ","))
	}
	endpoint := c.baseURL + pullTranscriptsEndpoint + "?" + query.Encode()
	req, err := c.newPullGet(ctx, endpoint)
	if err != nil {
		return nil, err
	}

	resp, err := c.do(req, operationPullList)
	if err != nil {
		return nil, fmt.Errorf("execute pull-list request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, pullStatusError("list pullable transcripts", pullTranscriptsEndpoint, resp)
	}
	envelope, err := c.servedPullEnvelope(resp, pullTranscriptsEndpoint)
	if err != nil {
		return nil, err
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read pull-list response: %w", err)
	}
	result, err := decodePullListResponse(body, envelope)
	if err != nil {
		return nil, fmt.Errorf("decode pull-list response: %w", err)
	}
	return result, nil
}

// GetPullTranscript fetches the village's metadata view of a single transcript
// (owner, visibility, served-blob content hash, publish contract version, …). It
// issues an authed GET to /api/v1/pull/transcripts/{id}. A non-2xx status (incl.
// 404 for a transcript the requester cannot pull — no existence leak) is returned
// as an actionable error. The caller runs NegotiatePull once before the FETCH
// stages — this method does NOT preflight the pull window.
func (c *VillageClient) GetPullTranscript(ctx context.Context, id schema.TranscriptID) (*schema.PullTranscriptInfo, error) {
	path := pullTranscriptPath(id)
	req, err := c.newPullGet(ctx, c.baseURL+path)
	if err != nil {
		return nil, err
	}

	resp, err := c.do(req, operationPullMeta)
	if err != nil {
		return nil, fmt.Errorf("execute pull-metadata request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, pullStatusError(fmt.Sprintf("get pull metadata for transcript %s", id), path, resp)
	}
	envelope, err := c.servedPullEnvelope(resp, path)
	if err != nil {
		return nil, err
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read pull-metadata response: %w", err)
	}
	result, err := decodePullTranscriptInfo(body, envelope)
	if err != nil {
		return nil, fmt.Errorf("decode pull-metadata response: %w", err)
	}
	return &result, nil
}

// GetPullTranscriptContent streams the transcript's blob bytes as served by the
// village. It is the conditional-GET path: when ifNoneMatch is non-empty it is
// sent verbatim as the If-None-Match header (the caller passes the locally-stored
// served-blob hash), and a 304 Not Modified response is reported as the
// ErrNotModified sentinel (body drained+closed, nil reader) so the caller skips
// re-download. On 200 the caller OWNS the returned io.ReadCloser and MUST Close
// it; the second return value is the server's ETag (served-blob hash, may be
// empty when the village has not computed one ⇒ caller falls back to a local hash
// compare). The caller runs NegotiatePull once before the FETCH stages — this
// method does NOT preflight the pull window.
func (c *VillageClient) GetPullTranscriptContent(ctx context.Context, id schema.TranscriptID, ifNoneMatch string) (io.ReadCloser, string, error) {
	path := pullTranscriptContentPath(id)
	req, err := c.newPullGet(ctx, c.baseURL+path)
	if err != nil {
		return nil, "", err
	}
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}

	resp, err := c.do(req, operationPullContent)
	if err != nil {
		return nil, "", fmt.Errorf("execute pull-content request: %w", err)
	}

	switch resp.StatusCode {
	case http.StatusNotModified:
		// Conditional GET hit: blob is current. Drain+close; signal via sentinel.
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return nil, resp.Header.Get("ETag"), ErrNotModified
	case http.StatusOK:
		// The blob carries its own publish-time contract and is not decoded
		// here, but an envelope this CLI does not read still stops the pull.
		if _, err := c.servedPullEnvelope(resp, path); err != nil {
			_ = resp.Body.Close()
			return nil, "", err
		}
		// Caller owns and must Close resp.Body.
		return resp.Body, resp.Header.Get("ETag"), nil
	default:
		err := pullStatusError(fmt.Sprintf("get pull content for transcript %s", id), path, resp)
		_ = resp.Body.Close()
		return nil, "", err
	}
}

// GetPullTranscriptAnnotations fetches the authored annotations for a transcript
// from the pull surface — PullAnnotation rows carrying the author as the caller
// may see them (a profile, or anonymous) beside the bare AnnotationSummary, so
// the caller can foreign-mark them and exclude its own authored rows during
// refresh. Either supported envelope is read (see DecodePullAnnotation).
// A non-2xx status is an actionable error. The caller runs NegotiatePull once
// before the FETCH stages — this method does NOT preflight the pull window.
func (c *VillageClient) GetPullTranscriptAnnotations(ctx context.Context, id schema.TranscriptID) ([]schema.PullAnnotation, error) {
	path := pullTranscriptAnnotationsPath(id)
	req, err := c.newPullGet(ctx, c.baseURL+path)
	if err != nil {
		return nil, err
	}

	resp, err := c.do(req, operationPullAnnotations)
	if err != nil {
		return nil, fmt.Errorf("execute pull-annotations request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, pullStatusError(fmt.Sprintf("get pull annotations for transcript %s", id), path, resp)
	}
	envelope, err := c.servedPullEnvelope(resp, path)
	if err != nil {
		return nil, err
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read pull-annotations response: %w", err)
	}
	result, err := decodePullAnnotations(body, envelope)
	if err != nil {
		return nil, fmt.Errorf("decode pull-annotations response: %w", err)
	}
	return result, nil
}

// newAuthedGet builds an authed GET request (Bearer apiKey) against the given
// full URL. The four pull GETs add the pull contract header through newPullGet.
func (c *VillageClient) newAuthedGet(ctx context.Context, url string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("create pull request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	return req, nil
}

// pullStatusError formats an actionable error for a non-2xx pull response. It
// names the operation, the endpoint path, the status code, and Village's own
// words, never the raw body, and gives status-specific remediation for the
// common 401/404 cases so the caller can act without inspecting the response.
func pullStatusError(op, path string, resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return explained(fmt.Errorf(
			"%s: peasant online returned 401 Unauthorized\n"+
				"  what: the pull request to %s was rejected as unauthenticated\n"+
				"  why:  your credentials are missing, expired, or invalid for this peasant online server\n"+
				"  fix:  re-authenticate with `peasant village login`, then re-run the pull",
			op, path), body)
	case http.StatusNotFound:
		return explained(fmt.Errorf(
			"%s: peasant online returned 404 Not Found\n"+
				"  what: %s is not pullable for your account\n"+
				"  why:  the transcript does not exist, or is not owned by or group-shared with you (public transcripts are not pullable)\n"+
				"  fix:  verify the transcript ID/URL, or ask the owner to share it with a group you belong to\n"+
				"  (%w)",
			op, path, ErrPullNotFound), body)
	case http.StatusNotAcceptable:
		return pullContractRefusedError(op, path, body)
	default:
		words := readRefusal(body)
		return explained(fmt.Errorf("%s: peasant online returned %s for %s: %s", op, words.status(resp.StatusCode), path, words.text), body)
	}
}
