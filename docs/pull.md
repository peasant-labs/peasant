# Village Pull Architecture

> How the elements in the **transcript pull surface** and matching Village API fit
> together — components, flows, and the
> allowed / NOT-allowed
> cases. Companion: [Peasant ↔ Village Auth Model](auth.md) (the authorization
> matrices and login model). The wire contract is the current **Village API
> OpenAPI spec**, generated and published by the
> `github.com/peasant-labs/schema` module.

`peasant village transcripts pull` retrieves a transcript (and the annotations
authored on it) that the requester **owns** or that is **group-shared** with them,
and lands it in a **separate** `village-pulls/` namespace plus the V34
`pulled_transcripts` / `pulled_annotations` tables. Pulled data is **foreign and
one-way**: it never enters the ingest (`peasant-sync/`) tree, the `sessions`
analytics tables, or the annotate-push candidate set.

---

## 1. Component map (ownership boundaries and interfaces)

Each box is owned by exactly one package. The arrows show the public interfaces
between packages. Network hops are marked `⇄ HTTP`.

```
                            PEASANT CLI process                                  │  VILLAGE server
                                                                                 │
 ┌─────────────────────────────────────────────────────────────────────────┐   │
 │ cmd/peasant  (CLI wiring — owns flags, output, exit codes)                │   │
 │                                                                           │   │
 │   village transcripts pull <ref>     buildVillageTranscriptsPullCommand   │   │
 │   village transcripts list [--local] buildVillageTranscriptsListCommand   │   │
 │   village transcripts context <ref>  buildVillageTranscriptsContextCommand│   │
 │   village annotations sync           buildVillageAnnotationsSyncCommand   │   │
 │                                                                           │   │
 │   requireVillageCredentials() ── auth gate (mirrors cmd_push.go) ─┐       │   │
 │   TurnsToEntries() → renderSessionContextHuman()  (OFFLINE render)│       │   │
 └───────────┬──────────────────────────────────────────────────────┼───────┘   │
             │ pipeline constructor + ParseTranscriptRef             │           │
             ▼                                                       ▼           │
 ┌──────────────────────────────────┐         ┌──────────────────────────────┐  │
 │ internal/pull  (Pipeline)        │         │ internal/auth (Credentials)  │  │
 │  OWNS the 9-stage staged flow    │◄────────┤  loopback OAuth login,       │  │
 │  DI ifaces (consumer-side):      │  creds  │  credentials.json (0600)     │  │
 │   • VillageReader                 │         └──────────────────────────────┘  │
 │   • PullStore                     │                                           │
 │   • FileSystem (ingest.FS)        │                                           │
 │   • Clock                        │                                           │
 │  PullManifest / ManifestVersion  │── on-disk provenance                     │
 └───────┬──────────────┬───────────┘                                           │
         │ client       │ store                                                  │
         ▼              ▼                                                        │
 ┌────────────────┐  ┌──────────────────────────┐                               │
 │internal/village│  │ internal/store (V34)     │                               │
 │ VillageClient  │  │  pulled_transcripts      │                               │
 │  NegotiatePull │  │  pulled_annotations      │                               │
 │  + 4 pure GETs │  │  CommitPull (1 SQLite TX)│                               │
 │  err sentinels │  │  UpsertPulledAnnotations │                               │
 │  (ErrNotMod… , │  │  ListPulledTranscripts   │                               │
 │   ErrPullNot…, │  └──────────────────────────┘                               │
 │   ErrPullContr)│                                                             │
 └───────┬────────┘                                                             │
         │ ⇄ HTTP  (Bearer apiKey)                                              │
         ▼                                                                      ▼
 ─────────────────────────────────────────────────────────────────────────────────
                                              ┌───────────────────────────────────┐
                                              │ village backend/internal/handler  │
                                              │  GET /api/v1/schema/version        │
                                              │      (pull window advertise)       │
                                              │  GET /api/v1/pull/transcripts      │
                                              │  GET /api/v1/pull/transcripts/{id} │
                                              │      …/{id}/content  (content_hash │
                                              │                       → ETag/304)  │
                                              │      …/{id}/annotations            │
                                              │  canPullTranscript()  ── ABAC seam │
                                              │  AuthRequired middleware           │
                                              └───────────────────────────────────┘
```

### Interface boundaries

| Boundary | Contract | Owner ↔ Consumer |
|----------|----------|------------------|
| Wire annotations array | **bare** `[]PullAnnotation` JSON (NOT `{"annotations":[…]}`) | village handler → `github.com/peasant-labs/schema` |
| `VillageReader` | `NegotiatePull` + 4 pure GETs; `*village.VillageClient` satisfies it structurally | `internal/pull` (declares) ← `internal/village` (impl) |
| `PullStore` | `CommitPull` (1 TX) + `UpsertPulledAnnotations` + 2 reads; `*store.Store` satisfies it | `internal/pull` (declares) ← `internal/store` (impl) |
| CLI ↔ pipeline | `ParseTranscriptRef` + `NewPipeline(reader, fs, store, clock, creds, pullsRoot)` | `cmd/peasant` ↔ `internal/pull` |
| `FileSystem` | reuses `ingest.FileSystem` (`OSFileSystem` prod, `MemFS` test) | `internal/pull` ← `internal/ingest` |
| HTTP pull surface | `/api/v1/pull/*` + `/schema/version` pull window, Bearer apiKey | `internal/village` ⇄ village handler |
| On-disk provenance | `pull-manifest.json` (`PullManifestVersion = 1`) | `internal/pull` (writes) → `cmd context` + e2e (read) |

The four pull GETs are **pure data calls** — they do NOT re-preflight the pull
window. The explicit **NEGOTIATE** stage (`VillageClient.NegotiatePull`) runs
**exactly once** per command (in the pipeline op, or once before the remote
`list` GET), mirroring how push splits `negotiate()` from the transport client.

Each of the four GETs sends the `Peasant-Pull-Contract` request header with the
newest pull contract this CLI reads (0.3.0). A village that advertises
`pullContractMaxVersion` serves the highest envelope it supports at or below
that and names it in the same response header; the response is decoded as
exactly that envelope, and any 0.3.z patch is read as 0.3.0. A response without
the header comes from a village that predates it and is decoded as the envelope
`NegotiatePull` settled (0.2.0 when nothing was negotiated). During a village
rolling deploy, a response from an instance that predates the header can be
decoded as a negotiated 0.3.0 and refused; the pull fails closed and a retry
fixes it.

---

## 2. Happy-path pull — the nine stages

`Pipeline.PullTranscript` runs a staged flow. Network-vs-local is marked; the two
"commit points" are the **dir rename** (filesystem) and the **DB-TX**
(`CommitPull`). Tested by `TestPullTranscript_HappyPath`
(`internal/pull/pipeline_test.go`) and end-to-end by the e2e harness.

```mermaid
sequenceDiagram
    autonumber
    participant CLI as cmd/peasant
    participant P as pull.Pipeline
    participant V as VillageClient
    participant Srv as village server
    participant FS as FileSystem
    participant DB as store (V34)

    CLI->>P: PullTranscript(ref, opts)
    Note over P: RESOLVE — done at CLI via ParseTranscriptRef (UUID or pasted URL → lowercased UUID)
    Note over P: AUTH-CHECK (local) — creds.IsLoggedIn()? else PullStatusNotLoggedIn
    P->>V: NEGOTIATE (network, ONCE)
    V->>Srv: GET /api/v1/schema/version
    Srv-->>V: pull window [min, current]
    P->>V: FETCH-META (network)
    V->>Srv: GET /pull/transcripts/{id}
    Srv-->>V: PullTranscriptInfo (ContentHash = served-blob hash)
    Note over P,FS: DIFF (local) — storedManifest.ServedBlobHash vs meta.ContentHash (RAW-vs-RAW)
    Note over P: [DryRun short-circuit here — zero mutation, reports would-be status]
    P->>V: DOWNLOAD (network) If-None-Match: storedETag
    V->>Srv: GET /pull/transcripts/{id}/content
    Srv-->>V: 200 blob bytes + ETag  (→ temp/memory)
    P->>V: FETCH-ANNOTATIONS (network)
    V->>Srv: GET /pull/transcripts/{id}/annotations
    Srv-->>V: []PullAnnotation (author identity)
    Note over P,FS: WRITE — stage blob+metadata+manifest into .tmp-{id}
    rect rgb(235,245,255)
    P->>FS: COMMIT POINT 1 — remove pullDir, rename temp → pullDir (copy+remove)
    end
    rect rgb(235,255,235)
    P->>DB: COMMIT POINT 2 — CommitPull (single SQLite TX: transcript + annotations)
    end
    P-->>CLI: REPORT — PullStatusPulled, AnnotationCount, ServedBlobHash
```

**Error doctrine (inverted fail-open vs push):** any failure in
`RESOLVE…FETCH-ANNOTATIONS` leaves **zero local mutation** (the temp dir, if
created, is removed). All network I/O completes into a temp dir / memory
**before** commit point 1.

---

## 3. Re-pull when already up-to-date — both fast paths

Idempotency has **two** routes to `up-to-date`, settled in DIFF order:

```mermaid
sequenceDiagram
    autonumber
    participant P as pull.Pipeline
    participant FS as FileSystem
    participant V as VillageClient
    participant Srv as village server

    Note over P: (A) Metadata RAW-hash fast-path (no DOWNLOAD)
    P->>FS: read stored pull-manifest.json
    FS-->>P: ServedBlobHash (RAW) + ServedETag (verbatim)
    P->>V: FETCH-META
    V-->>P: meta.ContentHash (RAW)
    alt storedHash != "" AND == meta.ContentHash AND !Force
        P-->>P: PullStatusUpToDate — no download, no rewrite
    else hashes empty/differ
        Note over P: (B) Conditional GET — 304 fast-path
        P->>V: DOWNLOAD  If-None-Match: storedETag (echoed VERBATIM)
        V->>Srv: GET …/content (If-None-Match)
        Srv-->>V: 304 Not Modified (server tolerant: quoted / W/ / raw)
        V-->>P: ErrNotModified sentinel
        P-->>P: PullStatusUpToDate — no rewrite
    end
```

The **ETag vs raw-hash split** (manifest `servedETag` vs `servedBlobHash`) is
deliberate: the ETag is the **transport token** (echoed verbatim as
`If-None-Match`, the village quotes it `"<hash>"`); the raw blob hash is the
**content-identity key** (always unquoted, what the metadata fast-path and
`pulled_transcripts.content_hash` compare). The server's `ifNoneMatchMatches`
(village `pull.go`) tolerates the quoted ETag, a weak `W/` prefix, and the raw
hash, all against the same hash. Tested by `TestPullTranscript_UpToDate_HashMatch`,
`TestPullTranscript_UpToDate_Via304`, and `TestPullTranscript_ETagHashSplit`
(peasant) and `TestPull_Content_ETag_And_304` (village `pull_test.go`).

**Annotation authors on an up-to-date copy.** A stored copy whose manifest names
a profile annotation author re-reads the annotations before either fast path,
unless the stored `annotationIdentityRevision` equals the listed one **and**
`annotationsConfirmedAt` is younger than
`defaults.PullAnnotationIdentityConfirmationMaxAge` (24 hours). The age bound
exists because the village does not move the revision when a viewer gains or
loses sight of a profile through a collective (peasant-labs/village#472): after
a day the re-read drops an author the viewer can no longer see. An author shown
differently triggers a full re-pull. A re-read that finds exactly the recorded
annotations and authors, under a known listed revision, advances the manifest's
revision and `annotationsConfirmedAt` in the same recoverable install as the
metadata update, so the next pull skips the read again. The bulk skip gate
(`pull.HeldIdentityCurrent`) applies the same rule. Pinned by
`internal/pull/testdata/annotation-identity-revision.yaml` and the `advance`
rows of `internal/pull/testdata/content-install.yaml`.

---

## 4. Failure + compensation — the rename ↔ DB-TX window

The **only** window where a partial state can survive is **between** the two
commit points: the rename succeeded but `CommitPull` failed.

```mermaid
sequenceDiagram
    autonumber
    participant P as pull.Pipeline
    participant FS as FileSystem
    participant DB as store (V34)

    P->>FS: COMMIT POINT 1 — rename temp → pullDir
    FS-->>P: ok
    P->>DB: COMMIT POINT 2 — CommitPull
    DB-->>P: ERROR
    rect rgb(255,235,235)
    P->>FS: COMPENSATE — RemoveAll(pullDir)
    alt removal ok
        P-->>P: PullStatusError (local files rolled back)
    else removal ALSO fails
        P-->>P: PullStatusError — name the orphan dir + instruct --force
    end
    end
```

**Cache / derived-index doctrine.** The V34 tables are a **derived index** of the
on-disk `village-pulls/` manifests; foreign pulled data is re-pullable, so a
files↔DB divergence is **repaired by `--force` re-pull**, never by manual DB
surgery (`schema_v34.go` doc).

**Re-pull-replace caveat.** The compensating `RemoveAll(pullDir)` restores the
exact pre-pull state **only for a first pull** (no prior dir). On a re-pull-replace
the prior good copy was already removed **before** the rename, so a DB-TX failure
leaves **no** local copy while the DB still holds the **old (stale)** row — not a
true restore. Under the cache doctrine this is acceptable: `--force` re-downloads
and overwrites the stale row. The pipeline does **not** save-old→backup.

**Known limitation (mirrors ingest M11).** The WRITE "publish" is `copy+remove`
(recursive `MkdirAll` + per-file `CopyFile` + `RemoveAll(src)`), **NOT** an OS
atomic rename. A crash mid-publish leaves a manifest-less partial dir with no DB
row; the derived-index doctrine + `--force` cover that window. Tested by
`TestPullTranscript_DBTxFailure_CompensatingRemoval`,
`TestPullTranscript_CompensationFailure_NamesOrphan`,
`TestPullTranscript_PreWriteFailure_ZeroMutation`, and the staging/rename failure
cases (`TestPullTranscript_StageFilesFailure_ZeroMutation`,
`TestPullTranscript_RenameDirFailure_Cleanup`) in `pipeline_test.go`.

---

## 5. Annotations sync — own-author exclusion

`peasant village annotations sync` (`Pipeline.RefreshOwnAnnotations`) refreshes the
**foreign** annotations other village users authored on the requester's **own**
pushed transcripts. It touches **no files** (annotations only) — a failure simply
leaves `pulled_annotations` unchanged.

```mermaid
sequenceDiagram
    autonumber
    participant P as pull.Pipeline
    participant V as VillageClient
    participant DB as store (V34)

    Note over P: AUTH-CHECK (local) + NEGOTIATE (network, ONCE)
    loop pages of pullable listing
        P->>V: ListPullableTranscripts(page, limit=100)
        V-->>P: PullListResponse
        Note over P: keep only OwnerUserID == creds.UserID (+ optional --session narrowing)
    end
    loop each OWN transcript
        P->>V: GetPullTranscriptAnnotations(id)
        V-->>P: []PullAnnotation
        Note over P: EXCLUDE a.AuthorUserID == creds.UserID (own-author) → result.Excluded++
    end
    P->>DB: UpsertPulledAnnotations(foreign rows)  — single TX
    DB-->>P: created / updated / skipped
    Note over P: status = pulled when created>0 || updated>0, else up-to-date
```

`transcript_id` on `pulled_annotations` has **no foreign key** — a refreshed
annotation may target an own pushed transcript that has no `pulled_transcripts`
row. Tested by `TestRefreshOwnAnnotations_ExcludesOwnAuthor`,
`TestRefreshOwnAnnotations_RealStore_CreatedThenSkipped`,
`TestRefreshOwnAnnotations_BySession`, and `TestRefreshOwnAnnotations_MultiPage`
(`internal/pull/refresh_test.go`), plus
`TestVillageSync_HappyPath_ForeignLandsOwnExcluded` (`cmd_village_stub_test.go`).

---

## 6. Allowed / NOT-allowed cases

Every row cites its existing test (file + test name). Authorization
allowed/denied (who may pull what) lives in [auth.md §4–5](auth.md); this section
covers **reference forms, idempotency, storage, error, and legacy** semantics.

### 6.1 Reference forms (`ParseTranscriptRef`)

A URL reference is accepted **only** when its path is the canonical
`/transcripts/<uuid>` shape (exactly one `transcripts` segment followed by exactly
one UUID segment; an optional trailing slash and query strings are allowed). The
parser anchors on the PATH SHAPE — it does **not** accept any URL whose last
segment merely happens to be a UUID — so collection-mismatch and extra-tail
lookalikes (`/users/<uuid>`, `/transcripts/<uuid>/annotations/<uuid>`) are
rejected rather than silently resolving the wrong UUID.

| Input | Outcome | Test |
|-------|---------|------|
| bare canonical lowercase UUID | ✅ `TranscriptRef{FromURL:false}` | `TestParseTranscriptRef` (`internal/pull/types_test.go`) |
| pasted village web URL `…/transcripts/<uuid>` (canonical shape; trailing slash + query string allowed) | ✅ UUID extracted, `FromURL:true` | `TestParseTranscriptRef` |
| **uppercase** UUID (bare or in URL) | ✅ case-normalized to lowercase | `TestParseTranscriptRef` |
| empty / whitespace | ❌ actionable empty-ref error | `TestParseTranscriptRef` |
| host-only URL / no `/transcripts/<uuid>` path | ❌ actionable "not a village transcript URL" | `TestParseTranscriptRef` |
| `/transcripts/<non-uuid>` slug, or bare non-UUID / truncated id / `<uuid>-extra` suffix | ❌ actionable "not a transcript UUID" | `TestParseTranscriptRef` |
| **wrong-collection** URL `…/users/<uuid>` | ❌ rejected on path shape — "not a village transcript URL" | `TestParseTranscriptRef` (`lookalike/wrong-path-shape`) |
| **extra-tail** URL `…/transcripts/<uuid>/annotations/<uuid>` | ❌ rejected on path shape (would otherwise extract the WRONG, annotation, UUID) — "not a village transcript URL" | `TestParseTranscriptRef` (`lookalike/double-uuid-path`) |
| pasted **foreign-village** URL (canonical shape) | ⚠️ host discarded; resolves against the **logged-in** village (typically 404) | `TestPullTranscript_ByURL` (`pipeline_test.go`) — current single-village behavior |

### 6.2 Idempotency outcomes (`PullStatus`)

| Situation | Status | Test |
|-----------|--------|------|
| fresh pull (no prior copy) | `pulled` | `TestPullTranscript_HappyPath` |
| stored RAW hash == server RAW hash, not `--force` | `up-to-date` (no download) | `TestPullTranscript_UpToDate_HashMatch` |
| conditional GET → 304 | `up-to-date` (no rewrite) | `TestPullTranscript_UpToDate_Via304` |
| `--force` (matching copy) | `pulled` (re-download + rewrite) | `TestPullTranscript_Force_BypassesDiff` |
| `--dry-run`, would download | `pulled` + `DryRun:true`, **zero mutation** | `TestPullTranscript_DryRun_WouldPull` |
| `--dry-run`, already current | `up-to-date` + `DryRun:true` | `TestPullTranscript_DryRun_UpToDate` |
| no server hash, byte-identical local copy | `up-to-date` (local recompute) | `TestPullTranscript_NoServerHash_LocalRecompute` |

### 6.3 Storage invariants

| Invariant | Holds because | Test / source |
|-----------|---------------|---------------|
| pulled blobs land **only** in `village-pulls/{host}/{id}/` | `Pipeline.pullDir` joins `pullsRoot` (= `defaults.VillagePullsDirPath`) | `TestPullTranscript_HappyPath` (asserts pull dir) |
| **never** writes `peasant-sync/` or `sessions` tables | pull path has no ingest/analytics dependency (foreign, one-way by design) | `internal/pull` imports (no ingest writer); e2e pollution gate |
| V34 tables are a **re-pull-repairable derived index** | `--force` re-downloads + overwrites; no manual DB surgery | `schema_v34.go` doc; `TestPullTranscript_Force_BypassesDiff` |
| pulled data is **never pushed back** | not in the annotate-push candidate set (foreign, one-way) | one-way-by-design; `cmd_village_pull.go` Long help |
| each pull dir carries `pull-manifest.json` (`PullManifestVersion = 1`) | `stageFiles` writes manifest alongside blob+metadata | `TestPullTranscript_HappyPath`; e2e asserts manifest |

### 6.4 Error doctrine

| Failure | Effect | Test |
|---------|--------|------|
| any pre-WRITE failure (auth/negotiate/meta/download/annotations/stage) | **zero local mutation** | `TestPullTranscript_PreWriteFailure_ZeroMutation`, `TestPullTranscript_StageFilesFailure_ZeroMutation`, `TestPullTranscript_StageMkdirFailure_ZeroMutation` |
| DB-TX fails after rename | compensating `RemoveAll(pullDir)`, `PullStatusError` | `TestPullTranscript_DBTxFailure_CompensatingRemoval` |
| DB-TX fails **and** cleanup fails | error names orphan dir + instructs `--force` | `TestPullTranscript_CompensationFailure_NamesOrphan` |
| an error is **never** reported as `up-to-date` | `classifyStatus` panics on nil; success reported directly by caller | `pipeline.go` `classifyStatus` doc; `TestPullTranscript_NotFound`, `TestPullTranscript_ContractError` |
| village too old (no pull window) | `contract-error` (fail **closed**, unlike push) | `TestNegotiatePull_MissingWindow_AbortsActionably` (`internal/village/pull_test.go`) |
| village refuses the requested pull contract (406), or serves one this CLI does not read | `contract-error`; the message says to upgrade the CLI | `TestPullGETs_ReadPersonFixtures` (`internal/village/testdata/pull_envelopes.yaml`) |
| not pullable / not found | `not-found` (404, no existence leak) | `TestPullTranscript_NotFound`; village `TestPull_NotFound_Variants` |

### 6.5 Legacy pre-envelope blobs

| Action | Allowed? | Test |
|--------|----------|------|
| **pull** a legacy (pre-`TranscriptContent`-envelope) blob | ✅ yes — pull is contract-agnostic on blob shape | (pull stages do not decode the blob) |
| **`context` render** a legacy blob | ❌ no — actionable "unsupported blob contract" (manifest-axis: empty `BlobContractVersion`; decode-axis: not a `TranscriptContent` envelope) | `TestVillageContext_LegacyBlob_ActionableError` (`cmd_village_transcripts_test.go`) |

Full legacy-blob rendering is not implemented. The command returns an actionable
unsupported-contract error rather than silently rendering incomplete content.

---

## 7. Manifest format (`pull-manifest.json`)

The per-transcript provenance record (`internal/pull/manifest.go`,
`PullManifestVersion = 1`) is the **on-disk source of truth** that the V34 tables
index. A **golden example** is committed in the `github.com/peasant-labs/schema`
module (embedded pull fixture `testdata/pull/manifest.example.json`) with a
round-trip shape-pin test.

| Field | Meaning |
|-------|---------|
| `manifestVersion` | `PullManifestVersion` at write time |
| `villageURL` / `villageHost` | full base URL pulled from; host = on-disk namespace key |
| `transcriptId` / `localSessionId` | village UUID; peasant SessionID at publish (round-trip correlation, optional) |
| `ownerUserId` / `ownerUsername` | village account identity of the owner |
| `servedETag` | **verbatim** ETag (possibly quoted) — re-pull conditional-GET token |
| `servedBlobHash` | **RAW** content-identity hash — the pull-idempotency key |
| `blobContractVersion` | push contract the blob was published under (empty ⇒ legacy → `context` errors) |
| `pullEnvelopeVersion` | pull-contract version the transfer negotiated under |
| `pulledAt` | unix-millis at WRITE time |
| `annotationIdentityRevision` | server-held annotation-author identity revision listed when the recorded authors were last read (absent = unknown; only equality against the listed revision is meaningful) |
| `annotationsConfirmedAt` | unix-millis just before the annotation read that last wrote or confirmed the recorded authors (absent = never recorded) |
| `annotations[]` | per-annotation `{contentHash, authorUserId, authorUsername}` provenance |

---

## 8. Collective bulk pull (`--collective`)

Explicit live pull references resolve through the shared account-scoped service:
exact case-insensitive names, UUIDs, and canonical `/collectives/<uuid>` or legacy
`/groups/<uuid>` URLs under the selected Village's full installation base path.
The server may disclose a visible nonmember collective; local membership is not a
second visibility policy. Ambiguous/unknown names and other installations fail
without tracking or forwarding credentials. All references resolve before any
tracking preference is written. After the required listing succeeds, each unique
explicit selection is tracked under the original action account, including an
empty eligible shelf. Tracking does not join, contribute, publish, or grant
permission. Credential rotation during resolution/tracking prevents that original
action from writing a preference under either principal. Dry runs retain their
existing read-only selection path with no added auth/detail or preference writes;
bare `--user` retains its existing membership discovery.

`peasant village transcripts pull --collective <ref>...` pulls every
transcript an accessible collective holds, and
`peasant village transcripts list --collective <ref>... [--limit N]` lists
the existing membership-based remote selection. Both contact the village and require login; both
narrow the pullable listing with the village's `collectives` filter (a
comma-separated identifier list, the shape the village declares).

A `--collective` value is a collective name (case-insensitive), a collective
UUID, or a pasted collective page URL under `/groups/<uuid>` or
`/collectives/<uuid>` (a trailing slash and a query string are allowed; the
last segment must be a collective identifier, so `/users/<uuid>` and
`/groups/<slug>` are refused as "not a collective page" rather than resolved
as a name — mirroring `ParseTranscriptRef`'s separation of a bare identifier
from a URL whose last segment is wrong). The flag is repeatable; several
values pull the union, each transcript once (client-side de-duplication, so a
transcript approved in two listed collectives is pulled once).

A collective holds the transcripts offered to it and approved, so a transcript
the caller owns but never shared with a listed collective is not part of the
selection. Required Village content/list authorization remains authoritative;
resolving a visible collective is not a grant to pull its transcripts.
Only eligible `approved` shares count; `pending`/rejected, public, and preview shares never do (the
[auth matrices](auth.md#4-authorization-matrices--web-vs-pull) apply unchanged).

### Contributor filter (`--user`)

`--user <username>` keeps only the transcripts one village account contributed.
Both `pull` and `list` take it, and it combines with `--collective`: with a
collective it narrows that collective to one contributor, and alone it spans
every collective the caller can pull from. `--user` alone needs no collective
argument, because the unfiltered pullable listing is already everything the
caller may pull, so filtering it by contributor is exactly "this account, across
my collectives".

The username matches case-insensitively, the same rule a collective name uses.
The filter runs client-side over the fully-paged listing, so it is exact: a
listing narrowed to one contributor pages to the end even without
`--collective`, because filtering a single page would under-report and make the
reported total a lie. The total is recomputed from the filtered set, so the
`Showing N of M` note stays truthful. An account with nothing in the selection is
an empty result, never an error — answering "no such account" would reveal which
accounts exist to a caller who can see none of their work.

`--user` is exclusive with a positional transcript reference on `pull`.
On `list`, combine `--local --user <username>` to filter already-pulled
transcripts by their stored owner username. This reads the local inventory
only, requires no login, and makes no Village request. Matching is
case-insensitive and exact; no matches produce an empty listing. Stored owner
names are snapshots from the last pull, not a live Village lookup.

Both remote listings show the first page by default. `--all` follows the pages
to the end, merges, and de-duplicates, so the listing matches what a pull would
take. A listing narrowed to one contributor (`--user`) always pages to the end,
because filtering a single page would under-report and make the reported total a
lie; it never prints a partial-page note. `--limit` sets the page size for the
remote listing only (`--local` reads the local inventory and refuses `--limit`).
`--local --collective` instead uses saved
per-transcript viewer disclosures for the selected account and normalized Village
installation, without network access. Multiple collectives are ORed, then
`--user` intersects the result. Missing or invalidated disclosures never match;
stale disclosures retain their original date. Unfiltered `--local` and
`--local --user` remain accountless. Signed-out collective filtering explains
those alternatives instead of selecting another account's observations.

After independently authorized content succeeds, association metadata is
refreshed through the dedicated viewer endpoint even for equal hashes, HTTP 304,
downloaded unchanged bytes, and the bulk skip gate. Metadata is account-private,
not content-manifest or inventory provenance. A transient metadata failure warns
on stderr without failing successful content; its JSON result is stale with the
prior date, or unknown without a fabricated date. A dedicated metadata 403/404 is
a newly dated invalidation, not a timeout. Required content errors still fail,
and bulk pulls continue and report any required failures. Dry runs do not observe
or persist associations. JSON retains its existing envelopes and adds the nested
`associationMetadata` result; warning text never goes to JSON stdout.

A village which predates the filter is refused rather than over-pulled. The
bulk pull negotiates the pull window once, before any download; a village that
predates the `collectives` filter advertises an older window there, so the CLI
aborts with a `contract-error` instead of listing — and pulling — everything.
A mistyped collective likewise fails before any download.

Tested by `TestCollectiveRefsFixtures` (`cmd/peasant/collective_ref_test.go`,
driven by `testdata/collective_refs.yaml`) for every accepted and refused
`--collective` form, by `TestVillagePullCollectivesFixtures`
(`cmd/peasant/cmd_village_pull_collective_test.go`, driven by
`testdata/village_pull_collectives.yaml`) for multi-page paging with
de-duplication, continue-on-error with a non-zero result, skip-gate pruning of
current transcripts, and skip-gate fallback to per-transcript checks, and by
`TestVillageUserFilterFixtures` (`cmd/peasant/village_user_filter_test.go`,
driven by `testdata/village_user_filter.yaml`) for the contributor filter on
both the listing and the bulk pull.

---

## See also

- [Peasant ↔ Village Auth Model](auth.md) — login, wire auth, command gates, the
  `canViewTranscript` vs `canPullTranscript` matrices, future seams.
- [End-to-end harness](e2e.md) — the pull round-trip + table-level pollution gate.
- current Village API OpenAPI spec, generated and published by the
  `github.com/peasant-labs/schema` module.
