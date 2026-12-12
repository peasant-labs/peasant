# Mounted owner identity screenshots for peasant PR #1387

PR #1387: `feat(owner)[minor]: project and show owner, author and producer on every local surface`

- **PR head SHA:** `05957bf985801056a4e756c171baff9a78337885`
- **Binary SHA-256 (prefix):** `d97afb47fbf2db2f…`
- **Theme control:** toggled via the real sidebar button (`switch to light mode` / `switch to dark mode`) with `document.documentElement.getAttribute('data-theme')` asserted after every toggle.
- **Data source:** throwaway isolated `HOME` / `XDG_*` world running the real built `./peasant` binary (`web start`), real Claude Code JSONL recordings ingested through `POST /api/v1/sync/ingest`, real local-owner claim via `POST /api/v1/local-owner/claim` against a localhost Village double (`alice-dev`), and real entry annotations created via `POST /api/v1/annotations/batch` (`human-web` and `outcome-classifier`) plus ingest-created `resolution-evidence-classifier`.

## Build & served provenance (`assertServedBuild`)

All three routes passed byte-for-byte chunk comparison against `web/out` and `./peasant` (mtime >= `web/out`):

| Route | Exported page | Markers asserted | Marker chunks |
| --- | --- | --- | --- |
| `/` | `index.html` | `session-owner`, `this computer` | `/_next/static/chunks/3531-aa2bd5f377d3ca5e.js`, `/_next/static/chunks/app/page-ef8277d5b3a39dee.js`, `/_next/static/css/1cbfcf3bb39e5919.css` |
| `/sessions/<projectHash>/` | `sessions/index.html` | `session-owner` | `/_next/static/chunks/3531-aa2bd5f377d3ca5e.js` |
| `/projects/<projectHash>/<sessionId>/` | `projects/index.html` | `producer adapter v`, `session-owner` | `/_next/static/chunks/app/projects/%5B%5B...segments%5D%5D/page-e694dd4a1ecc1afc.js` |

## Captures & asserted identity text

| File | Surface | Theme | Viewport | Asserted identity text |
| --- | --- | --- | --- | --- |
| `home-root-list-dark.png` | Home root session list (`RootSessionList.tsx`, `/`) | dark | 1440×900 | `owner @alice-dev`, `owner this computer` |
| `home-root-list-light.png` | Home root session list (`RootSessionList.tsx`, `/`) | light | 1440×900 | `owner @alice-dev`, `owner this computer` |
| `home-root-list-390-dark.png` | Home root session list responsive (`/`) | dark | 390×844 | `owner @alice-dev`, `owner this computer` (`overflowX: 0`) |
| `home-root-list-390-light.png` | Home root session list responsive (`/`) | light | 390×844 | `owner @alice-dev`, `owner this computer` (`overflowX: 0`) |
| `all-sessions-dark.png` | All sessions list (`AllSessions.tsx`, `/?browse=flat`) | dark | 1440×900 | `owner this computer`, `owner @alice-dev` |
| `all-sessions-light.png` | All sessions list (`AllSessions.tsx`, `/?browse=flat`) | light | 1440×900 | `owner this computer`, `owner @alice-dev` |
| `grouped-sessions-dark.png` | Grouped local sessions (`GroupedSessionRows.tsx`, `/sessions/<projectHash>/`) | dark | 1440×900 | `owner @alice-dev`, `owner this computer` |
| `grouped-sessions-light.png` | Grouped local sessions (`GroupedSessionRows.tsx`, `/sessions/<projectHash>/`) | light | 1440×900 | `owner @alice-dev`, `owner this computer` |
| `transcript-detail-dark.png` | Transcript reader prelude (`SessionDetailV2.tsx`, `/projects/<projectHash>/<id>/`) | dark | 1440×900 | prelude owner/producer **absent** (see below); 3 chips carry `data-author`/`data-owner` |
| `transcript-detail-light.png` | Transcript reader prelude (`SessionDetailV2.tsx`, `/projects/<projectHash>/<id>/`) | light | 1440×900 | prelude owner/producer **absent** (see below); 3 chips carry `data-author`/`data-owner` |
| `turn-label-chip-dark.png` | Turn label chips (`SessionDetailV2.tsx` / `TurnLabelPopover.tsx`) | dark | 1440×900 | `good` (`author this computer · owner @alice-dev`), `neutral` (`author withheld · owner @alice-dev`), `present` (`author withheld · owner @alice-dev`) |
| `turn-label-chip-light.png` | Turn label chips (`SessionDetailV2.tsx` / `TurnLabelPopover.tsx`) | light | 1440×900 | `good` (`author this computer · owner @alice-dev`), `neutral` (`author withheld · owner @alice-dev`), `present` (`author withheld · owner @alice-dev`) |

### Backend API evidence

- Session `11111111-1111-4111-8111-111111111101` (claimed): `owner.kind = "village"`, `owner.username = "alice-dev"`, `adapterVersion = 6`.
- Session `22222222-2222-4222-8222-222222222202` (unclaimed): `owner.kind = "local"`, `adapterVersion = 6`.
- Entry 1 (`human-web`, `quality.turn_outcome = good`): `owner = village @alice-dev`, `author = local`.
- Entry 3 (`outcome-classifier`, `quality.turn_outcome = neutral`): `owner = village @alice-dev`, `author = unknown`.
- Entry 3 (`resolution-evidence-classifier`, `quality.resolution_evidence = present`): `owner = village @alice-dev`, `author = unknown`.
- Browser `pageErrors = 0`.

## Variants not produced & visual inspection notes

1. **Transcript reader prelude owner/producer line (`SessionDetailV2.tsx`) is absent on the real production route**: `SessionDetailV2Positioned` does not fetch `GET /api/v1/sessions/{id}` and receives its `detail` from the WS opening frame (`SessionDetailHeaderPayload`), which lacks `owner` and `adapterVersion` in schema `v0.71.1` (documented in PR #1387's Known Gaps). Consequently, neither `[data-testid="session-detail-owner"]` nor `producer adapter v6` rendered on `/projects/<projectHash>/<id>/`.
2. **Pulled transcript (`kind: "foreign"`) & withheld-owner session (`kind: "unknown"`)**: not produced because no live Village was available to pull transcripts from, and we did not fake owner fields with DOM edits or request interception.
3. **`home-root-list-390-{dark,light}.png` (390px responsive)**: document `overflowX = 0`, but inside the table only `session | project | turns | duration` fit (`when` and `status` require horizontal table scrolling), the `session` column wraps titles to 1–2 words per line and wraps `owner @alice-dev` onto 3 lines, and the floating feedback button overlaps the right edge of the row divider.
4. **`all-sessions-{dark,light}.png`**: row titles are truncated without an ellipsis (pre-existing).
5. **`transcript-detail-{dark,light}.png`**: bottom status bar shows `annotations 0` while 3 entry-level label chips (`good`, `neutral`, `present`) are rendered in the turns (pre-existing). A short vertical scrollbar/caret tick appears at the right edge of the divider below turn `#1a`.
6. **`turn-label-chip-{dark,light}.png`**: chip `author`/`owner` values live in `title`, `data-author`, and `data-owner` attributes (visible chip text is the label value, matching the PR description); because the short session fits in one viewport, these PNGs have the same framing as `transcript-detail-{dark,light}.png`.
7. **Desktop chrome check**: sidebar chrome, typography, dark/light contrast, and owner lines on Home, All Sessions, and Grouped Sessions all render cleanly with no overlaps or clipped owner text.
