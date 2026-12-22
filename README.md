# photoscrawl

Search and rank your Apple Photos library from a local `photos.sqlite` archive.
Each result links to source metadata or observations so you can check why a
photo matched. The archive indexes your library without backing up originals.

`crawl` reads Photos metadata, indexes files already on this Mac and leaves
Photos unchanged. `import-apple` reads private snapshots of Apple's databases.
Classification uses local metadata rules by default. Review the network and
privacy implications below before requesting iCloud downloads, place lookups
or remote model uploads and evaluations.

## Installation

Current builds require macOS 13 Ventura or later on Apple silicon or Intel. `photoscrawl` uses
native Objective-C/CGO bridges to PhotoKit, CoreLocation, MapKit, CoreImage,
CoreGraphics, and ImageIO, so release archives are intentionally
Darwin-only. Download the archive for your architecture from GitHub Releases,
extract `photoscrawl`, and place it on your `PATH`.

```sh
photoscrawl --version
```

Use `photoscrawl <command> --help` to list options. Omit optional filters to
use their defaults. Explicit empty or whitespace-only selections, paths and
model options are errors, including repeated options. Use `--query=--word`
for a literal value that looks like another flag.

## Development

Building from source requires Go 1.27.0 or later and the macOS SDK. The preferred
build toolchain is Go 1.27.5, selected by the `toolchain` directive in `go.mod`.
Use the preferred toolchain for builds to include the latest standard-library
security fixes; Go 1.27.0 remains the source compatibility minimum.

The Makefile exposes the same core targets as the other OpenClaw crawler
repositories:

```sh
make help
make build
make check
make snapshot
```

CI runs `make check` on native macOS with the preferred Go toolchain and on
Linux without CGO using the declared Go 1.27.0 minimum. The portable check covers
archive logic and synthetic providers; release builds remain macOS-only.
`devenv shell verify` runs the same gates with the Nix environment pinned to Go
1.27, including its formatter.

`make snapshot` builds local GoReleaser artifacts without credentials and never
publishes them. Release builds explicitly target macOS 13 even when compiled
with a newer SDK. A GoReleaser build hook checks every binary's deployment target
before signing; native CI exercises the same hook for both architectures.

On macOS, `go test -v -run TestExportNativeIntegration ./cmd/photoscrawl` builds
the CLI with a required synthetic PhotoKit library. It exercises native export
cancellation, late callbacks, and filesystem failures without accessing Photos.

## Releases

Official releases run only through the manual **Release (unified)** GitHub
Actions workflow, which signs and notarizes the Darwin artifacts before
publishing them. First run the workflow on the release-preparation merge commit
with `-f dry_run=true` and require it to pass. Create an annotated `vX.Y.Z` tag
on that same commit using the fleet release signing key, verify it with
`git -c gpg.ssh.allowedSignersFile=.github/release-allowed-signers verify-tag vX.Y.Z`,
and push the verified tag. Then dispatch the publishing run from `main`:

```sh
gh workflow run release-unified.yml --repo openclaw/photoscrawl -f version=X.Y.Z
```

To validate the release pipeline without creating a tag or publishing artifacts,
pass the current version and `-f dry_run=true` to the same workflow command.

`make release` refuses local publishing and prints that exact command.

## Finding and ranking photos

After `import-apple`, the archive holds the signals Photos already computed:
named faces with eye state and quality, per-photo aesthetic and blurriness
scores, screenshot subtypes, and duplicate flags. The commands below read
those signals and never change Photos.

- `find` filters by required people, date range, place, text, and media.
- `rank` orders a set best first and can keep the best few per burst, time
  gap, or day. It ranks by one quality score (aesthetic, lowest named-face
  quality, and subject focus); a missing signal takes the median of the
  photos being ranked, so photos without faces are not penalized.
  With `--group day`, each local date has one `--per-group` limit, even when
  photos from other time zones fall between its first and last captures.
  `rank --gap-seconds` and `forgotten --gap-hours` require finite gaps that
  fit in a Go duration (about 292 years).
- `junk` lists screenshot, blurry, eyes-closed, and duplicate candidates with
  the signal values and a suggested photo to keep instead. These are review
  candidates, not decisions. Open-eye replacements must include every named
  person in the closed-eye photo.
- `similar` finds photos sharing model terms and Apple labels with a seed,
  outside the seed's own moment; `forgotten` finds strong photos in no user
  or shared album; `sheet` renders numbered contact sheets.
- `share-check` is an advisory privacy gate: a photo passes only when its
  saved model reply includes a privacy assessment and no sensitive category.
  Unrecognized sensitivity phrases require review, even when they do not
  match a known blocked category. Only narrowly recognized absence and
  people-presence notes can pass without a category match.
  Show photos to a person before sending them anywhere.

`find`, `rank`, `junk`, `similar`, `forgotten`, and `share-check` accept
`--exclude-ids-file` with archive IDs or Photos local identifiers, so callers
can skip photos they already handled.

ID lists and `sheet --files-file` accept a JSON array of nonempty strings or
one entry per line. Malformed quoted JSON arrays are rejected, so a broken
exclusion list cannot silently lose entries. Bracketed filenames such as
`[cover].jpg` still work in newline lists. For a filename that itself starts
like a JSON array (for example, `["cover"].jpg`), use `./` before the relative
path or encode it in a JSON array.

Quality and eye-state decisions use detected faces from the Photos database.
Search-index person labels remain searchable but do not count as additional
faces with unknown eye state.

Duplicate candidates use positive Photos group IDs or matching primary-original
resource hashes. Auxiliary thumbnails, edits, and paired resources cannot prove
that two assets are duplicates. Similarity frequencies exclude retained deleted
assets, hidden assets, and videos.
Common-feature pruning starts at 40 live, visible images, so small libraries can
still return label-overlap matches.
Explicit hidden or video seeds can find visible image matches; their labels do
not inflate the comparison corpus. Contact sheets allow up to 64 tiles per page
and 2048 pixels per tile, with a 16-megapixel (64 MiB RGBA) canvas limit. Reduce
`--per-sheet` or `--tile` when their combination exceeds that limit.
Sources above 64 megapixels produce placeholders. Dimensions are checked before
Go decoding or native rendering, and rendered output is checked before decoding.

Schema 6 archives cannot be opened by older binaries. Stop every process that
uses an archive and keep the previous binary. Before upgrading, make a
consistent SQLite backup in a private directory (replace the example paths):

```sh
umask 077
sqlite3 /path/to/photos.sqlite ".backup '/private/backup/photos-before-schema6.sqlite'"
```

Upgrade every process together, then run `photoscrawl init --db
/path/to/photos.sqlite` once. To roll back, stop every process again, copy the
backup to a **new** database filename with no existing `-wal` or `-shm` files,
and point the previous binary and all archive consumers at that copy with
`--db`. Keep the upgraded archive separately. Recovery restores the backup's
state; imports and classifications performed after the backup are not included.
There is no in-place schema downgrade.

## First Commands

```sh
go run ./cmd/photoscrawl metadata --json
go run ./cmd/photoscrawl init --json
go run ./cmd/photoscrawl status --json
go run ./cmd/photoscrawl status --full-check --json
go run ./cmd/photoscrawl crawl --library "$HOME/Pictures/Photos Library.photoslibrary" --json
go run ./cmd/photoscrawl import-apple --library "$HOME/Pictures/Photos Library.photoslibrary" --json
go run ./cmd/photoscrawl crawl --provider sqlite --library "/path/to/scratch.photoslibrary" --json
go run ./cmd/photoscrawl classify --limit 100 --json
go run ./cmd/photoscrawl classify --local-model gemma4:e4b --limit 20 --json
go run ./cmd/photoscrawl classify --local-model photoscrawl-qwen3-vl-8b --local-model-api openai --local-model-url http://127.0.0.1:1234/v1 --limit 20 --json
go run ./cmd/photoscrawl classify --local-model photoscrawl-qwen3-vl-8b --local-model-api openai --local-model-url http://127.0.0.1:1234/v1 --allow-icloud-downloads --limit 20 --json
go run ./cmd/photoscrawl search --query "drone beach portugal" --json
go run ./cmd/photoscrawl timeline --from 2026-05-27T00:00:00Z --to 2026-05-28T00:00:00Z --json
go run ./cmd/photoscrawl open --id asset:<id> --json
go run ./cmd/photoscrawl export --id asset:<id> --output /path/to/export --json
go run ./cmd/photoscrawl export --id asset:<id> --output /path/to/export --timeout 2m --json
go run ./cmd/photoscrawl neighbors --id asset:<id> --json
go run ./cmd/photoscrawl people --json
go run ./cmd/photoscrawl find --person "Alex" --person "Sam" --from 2026-07-01 --to 2026-07-14 --place italy --rank quality --json
go run ./cmd/photoscrawl rank --from 2026-07-12 --to 2026-07-14 --group day --per-group 5 --json
go run ./cmd/photoscrawl junk --kind screenshots --older-than 90d --exclude-ids-file hidden.json --json
go run ./cmd/photoscrawl evidence --row-id asset:<id> --json
go run ./cmd/photoscrawl place-context --input <private-eval-run>/metadata/E001.json --json
go run ./cmd/photoscrawl place-card --input <crawlkit-cache-dir>/place-context/<key>.json
go run ./cmd/photoscrawl place-backfill --json
go run ./cmd/photoscrawl eval-card --library "$HOME/Pictures/Photos Library.photoslibrary" --allow-icloud-downloads --limit 1 --models gemma4:31b-cloud --ollama-url https://ollama.com/api --json
```

`status` reports the resolved archive filename used by `init` and other archive
commands. Only a nonexistent archive is reported as missing; filesystem errors
are returned to the caller. Routine writable opens inspect live WAL archives
through a read-only connection, including when `-wal` and `-shm` sidecars are
present. A rollback journal, or a recovery or locking error during that read,
falls back to a verified private snapshot. Run `status --full-check` to
explicitly make that snapshot and run SQLite's `quick_check`; this requires
temporary free space for the archive copy.

Default runtime paths come from crawlkit platform dirs. The primary database is
`photos.sqlite` under the crawlkit data dir; provider caches and exported
originals use the crawlkit cache dir.

Original exports wait until completion by default. `export --timeout <duration>`
opts into a time limit (`0` keeps the unlimited default). Ctrl-C or an expired
deadline cancels the native PhotoKit resource request and removes its temporary
file. A completed export atomically replaces the destination; failures preserve
an existing file. PhotoKit reads the active system library; `export` cannot target
a separate Photos library.

`crawl` tries PhotoKit first for metadata. PhotoKit enumerates the active system
Photos library; the `--library` path is validated and recorded as the requested
source. If PhotoKit is unavailable or denied, the crawler falls back to a verified
private copy of `database/Photos.sqlite` and labels that evidence as
`photos_sqlite_snapshot`.

The SQLite fallback discovers the numbered album-membership table from the
snapshot schema, including the macOS 27 generation-34 layout. It requires one
unambiguous mapping with the expected asset and album columns; unsupported or
ambiguous layouts fail with an album-mapping error before importing assets.

`crawl` does not export originals or force iCloud downloads. It records already
local package media paths for derivatives/renders/originals when they exist, so
content classification can use local files without changing Photos or iCloud
state. Every imported asset is queued for `classify`.

`import-apple` makes verified, consistent copies of Apple Photos' live
databases in a private temporary directory, reads those copies, and removes
them when the import finishes. It
adds Apple's existing named-person records, search index, original camera and
EXIF details, edit state, and Photos quality scores to `photos.sqlite`:
captions, keywords, detected text, scene labels, activities, venues, dates,
places, people, camera/source clues, and photo types. Both the current
`psi.sqlite` search index and the newer `leo.sqlite` layout are supported. The
import is an authoritative refresh of only the Apple-derived observation rows;
it never writes to the Photos library or uploads the source databases.

Each Apple import reads faces and photo metadata from one verified private copy
of `Photos.sqlite`. The archive's schema and library binding use the same
non-mutating preflight as other writable commands, with snapshot fallback for
rollback journals or recovery and locking errors.

Apple's Photos database is a private schema and can change between macOS
releases. The importer validates every required table and column before it
writes observations, so an unknown schema fails closed instead of silently
mislabeling photos.

After upgrading an existing archive to this version, run `photoscrawl init
--json` once before `status`, `search`, or other read-only commands. This
applies the required archive migration without recrawling media. If macOS
reports `operation not permitted` while opening the Photos database, grant Full
Disk Access to the installed `photoscrawl` executable in **System Settings →
Privacy & Security → Full Disk Access**, then rerun the import from the logged-in
macOS session or its background worker.

Crawls merge into the archive. An asset missing from a later enumeration stays
live; only an explicit provider deletion signal creates a tombstone. After a
PhotoKit enumeration, `crawl` asks PhotoKit about the live assets it did not
return and tombstones those PhotoKit confirms are gone (reason
`absent_from_photos_library`), so photos deleted and then purged from Recently
Deleted leave search. This needs full Photos access; with limited access, or
when the check fails (`absence_check_error`), they stay live. Asset
tombstones retain their reason and also tombstone archived resource rows such as
derivatives and thumbnails. A later explicit live record restores the asset and
the resources present in that record without discarding other archive history.

Use `crawl --new-only` to discover new assets without refreshing existing ones.
It imports new assets with their resources, evidence, and classification queue
entries, but preserves all existing asset state, including active claims,
fingerprints, deletions, and classification results. Existing assets without
crawl history are also preserved; ambiguous provider aliases still fail closed.
New tombstones are recorded without classification. Deletions and restorations
of existing assets wait for a later full crawl.

Full crawls refresh local resource paths and availability without reclassifying
unchanged content or resetting classification claims and recovery reservations.
A separate classification-input fingerprint in the existing sync state ignores
iCloud locality and package previews, while retaining metadata and content changes.
Previously unavailable images become eligible when a local preview appears,
after any active classification claim finishes. Failed iCloud downloads also
become eligible when a local image appears; model failures retain their retry
cooldown. Download flags track current locality without resetting queue state.
Local metadata observations and their search entries refresh with that locality;
saved model observations are preserved without another model call.
Existing schema-6 archives need no migration: unchanged assets establish their
baseline without reclassification. An asset that changed before its first new
baseline is conservatively requeued once; modification dates alone cannot rule
out metadata changes.

The result reports `new_only: true` and `assets_skipped`, and the saved snapshot
is marked as discovery-only. This does not advance full-refresh cursors or
`status`'s last-import time, update an existing library's snapshot pointer, or
check absent assets. Run a normal `crawl` to apply deferred changes and refresh
the library; discovery still enumerates provider metadata and does not reduce
that provider work.

For local model runs, `model_run.started_at` records when classification
began and `completed_at` records when the run finished. Existing history
keeps its original timestamps.

`classify` drains that queue into evidence-backed local metadata observations.
With `--local-model <model>`, it also sends image bytes to a local Ollama or
OpenAI-compatible vision server and stores typed candidate
observations:
scene summaries, visible-text summaries, place-type/name/venue candidates,
objects/foods, anonymous people presence, privacy hints, cluster terms, and
uncertainties. These are evidence-backed model observations, not durable
people/place/trip truth.

By default, local-model classification only reads images already stored on the
Mac. With `--allow-icloud-downloads`, missing images are requested from PhotoKit
as bounded 1600-pixel JPEG previews. Each preview is removed after its model
result is stored, so classification does not accumulate an originals archive.
A preview that PhotoKit has not delivered within two minutes fails that asset
instead of stalling the run, and cancelling a run stops an in-flight download.

Local-model endpoints must resolve entirely to loopback addresses. Redirects
are checked under the same rule. Evidence records the actual response endpoint
and that image bytes were transmitted over the loopback interface.

OpenAI-compatible requests use a 2048-token completion budget. Set
`--local-model-max-tokens` to a positive integer to override it; the flag takes
precedence over `PHOTOSCRAWL_LOCAL_MODEL_MAX_TOKENS`. Invalid values fail before
archive mutation. Ollama requests are unchanged. Provider-specific reasoning
parameters are not sent. A larger budget is not a guarantee of completion.

A `length` finish reason fails as truncation before parsing, even if the content
looks complete. Finish reason and typed prompt/completion/total/reasoning token
usage appear in classification output, model-run metadata and successful
evidence. Unknown finish reasons are recorded as `unknown`. HTTP failures retain
only status and typed usage; provider error prose and unsuccessful model output
are never persisted. There are no automatic retries or parser salvage.

`plan-model-upload` previews an explicit selection for a proposed HTTPS
OpenAI-compatible endpoint without HTTP requests, credential reads, PhotoKit
exports, or queue changes:

```sh
mkdir -m 700 "$HOME/photoscrawl-private"
photoscrawl plan-model-upload --ids-file "$HOME/photoscrawl-private/selection.json" --model example-model --endpoint https://gateway.example/v1 --output "$HOME/photoscrawl-private/upload-plan.json" --json
```

On macOS, planning disables dataless-file materialization while inspecting images
and removes inherited ACLs before writing the manifest. Selection files must be
owner-private and contain a JSON string array or one asset ID per line. The
destination parent must also belong to the invoking user and be owner-private.
Its ancestors must be owned by the invoking user or root and must not allow
non-sticky group/other writes. Staging and publication use the held directory.
On macOS, ancestor ACLs that grant directory mutation are also rejected.
Destinations under Desktop, Documents, iCloud Drive, CloudStorage, Dropbox and
OneDrive are rejected. Choose an unsynced folder such as the example above;
filesystem checks cannot detect every third-party or custom sync configuration.
Network-backed stores are rejected before content reads. Linux proof builds
allow ext, XFS, Btrfs, tmpfs and ramfs; other filesystems fail closed.
On macOS, only ownership-enforcing APFS/HFS volumes are supported and extended
ACLs are rejected.

The owner-only version 2 preview binds the archive file identity, exact endpoint
and model, source library, classification fingerprint and resource kind and path.
It records the size and SHA-256 of both the local file (`image_bytes`,
`image_sha256`) and the exact image prepared for upload (`upload_bytes`,
`upload_sha256`). Every selected ID gets a fixed upload, skipped or unavailable
disposition. Unknown or ambiguous IDs and duplicate aliases fail.
Hidden, deleted and non-image assets are skipped. Only local JPEG and
PNG files up to 16 MiB and 16,777,216 pixels that can be parsed, stripped
and decoded are candidates.
Missing, malformed and unsupported files (including WebP) stay unavailable.
Assets without a classification-input fingerprint also stay unavailable.
The selection is limited to 1,000 IDs and the preview expires after one hour.
Existing output files are never replaced. Keep the selection and manifest
outside the repository.
The preview reports counts, the destination host, manifest path, expiry and
`manifest_sha256`. Review the private file before proceeding. Check the model,
HTTPS endpoint and every resource marked `upload`.

Before sending, photoscrawl removes embedded photo metadata, including GPS,
XMP, IPTC, text, comments and JPEG thumbnails or trailing images. It preserves
the compressed pixels and colour information, including ICC profiles. These
profiles can identify a device or profile author. For JPEG it keeps only the
orientation tag in EXIF when needed. For animated PNGs it sends only the
default image. The local file stays unchanged.

**Visible content such as street signs, faces and addresses still reaches the
host**, along with the model ID and observation prompt. Choose a host you
trust with that information.

**Remote upload is off by default.** The preview stays `executable: false`.
Only `execute-model-upload` accepts it, with its exact SHA-256 from the preview
and fresh `--allow-model-upload` consent on every invocation. Replace the
placeholder below with the digest you reviewed. Use the same archive for both
commands. Regenerate any version 1 preview before uploading.
Supply the **name** of an environment variable holding your bearer
token, or use `--token-file` with an owner-only local regular file (mode 0600,
up to 8 KiB) outside synced folders. Never put the token in the URL or command.

```sh
photoscrawl execute-model-upload --manifest "$HOME/photoscrawl-private/upload-plan.json" --manifest-sha256 REVIEWED_SHA256 --token-env MODEL_GATEWAY_TOKEN --allow-model-upload --json
```

The command prints the destination host to stderr before sending. It checks
the entire selection first, then repeats metadata removal and checks both
digests and sizes before each request. Changed plans, dispositions, archive
identities, fingerprints or resources require a new preview. Skipped and
unavailable entries never become uploads. There are no downloads, probes,
redirects, ambient proxies, automatic retries or fallbacks. Each HTTPS
request is limited to 22 MiB after encoding and each response to 1 MiB.
If the service reports a model ID, it must match the planned ID exactly.
Only complete, non-refused responses
matching the observation prompt's schema and passing prompt-echo checks are
saved as classifications.

Execution stops at the first error. Once a request has been attempted, it
reports aggregate counts even on failure. The first image may already have
been sent even if authentication fails. Repeating the command sends the
selected images again. The private archive records both sizes and digests
for each attempt. Failed requests retain only safe status or category details.
Pending and failed requests leave transmission unconfirmed.
Treat those files as potentially disclosed.
Successful evidence and searchable observations are separate for each endpoint
and model. The local classifier, its settings and its queue stay independent.

Reserved recovery is opt-in and uses the existing archive schema:

```sh
photoscrawl reserve-classification --ids-file /private/failed-assets.json --output /private/recovery.json --duration 30m --json
photoscrawl classify --reservation /private/recovery.json --local-model example-model --local-model-api openai --json
photoscrawl release-classification --reservation /private/recovery.json --json
```

Selection files and manifests use the same private local-storage rules as upload
plans. The output parent must be an unsynced owner-private folder with trusted
ancestors. The selection is a JSON string array or one ID per line.

Reservation creation atomically selects 1–1,000 explicitly named failed or
unavailable assets, rejects unknown/ambiguous IDs, duplicates and active claims, and writes a new owner-only manifest.
It never replaces a file. Only workers given that manifest can claim its cohort;
`--limit` and `--all` remain bounded by the cohort. A model is required. Reserved
rows use separate pending/done states, so ordinary classifiers (including the
released ordinary-lease selector for compatible schema-6 archives) cannot consume them. Schema and ordinary selection
are unchanged. Use the current binary to manage reservations; older tools do not
understand their lifecycle or report their counts as ordinary pending work.

The default lifetime is 30 minutes; lifetimes are positive and at most one hour; there is no renewal. Cancellation
returns unfinished claims to the reserved cohort, and completed attempts stay
reserved until explicit release or expiry. Release is transactional, idempotent,
and invalidates in-flight writers before returning the verified released count.
Failed cleanup leaves the reservation in place. On expiry, the next current
ordinary classifier releases completed states and restores unfinished failures;
older classifiers alone do not perform that cleanup. A process crash can leave
its claims unavailable until release or expiry. Changed-input recrawls invalidate
the reservation for those inputs; stale worker results and later reservation
cleanup cannot overwrite the new queue rows. Ordinary automatic retry cooldowns
apply after failed rows are released.

A worker that cannot read or download an image leaves its original failure
available to the next reserved worker, without resetting the retry cooldown.
Expiry during a run stops further claims and retains the counters and model-run
record for work already committed; an already-expired manifest fails at startup.

`neighbors` returns source-level adjacent assets only. It does not create trips,
people, places, or clusters. Current reasons are deterministic archive facts:
same burst id, same album id, same resource hash, nearby creation time, nearby
raw GPS, and shared local observation labels.

Hash-neighbor evidence refers to the specific matching resources and their
recorded hashes. Multiple resource matches retain their evidence even when
they share one neighbor reason.

`timeline` returns raw geotagged asset observations for one explicit half-open
time range. It includes `--from` and excludes `--to`, comparing and ordering
RFC 3339 timestamps by instant at the precision stored in the archive.
It preserves the asset and location-observation identifiers and
reports upstream horizontal accuracy when available. It does not infer stops,
routes, trips, or events.

Timeline uses the same archive schema checks as other queries and excludes
retained asset tombstones even when their classification queue rows are absent.

`place-context` enriches one asset's own latitude/longitude/accuracy/time into
an address hierarchy and nearby points of interest (POIs). On a cache miss
this sends coordinates to Apple for reverse geocoding and MapKit search.
Builds using the macOS 26 SDK or newer use MapKit for reverse geocoding on
macOS 26 and later. Other builds use CoreLocation. An empty POI search records
`poi_status: "none"`. Provider errors fail the command. Text output shows a
place card with areas of interest under map context. Use `--json` for provider
evidence.

Cached place evidence is shared by coordinates, accuracy, and search radius.
Each response retains the current request's asset, image, and capture time while
preserving the provider evidence's original generation time.

Numeric place input must parse completely and be finite. Numeric strings may
include surrounding whitespace and scientific notation.

`place-card` renders cached provider evidence into the same deterministic
Markdown card without re-calling providers. It keeps address detail, normalizes
map context, caps useful POIs, and omits raw coordinates, warnings, provider
counts, provenance, and invented confidence. It is for eval harnesses and
private provider experiments.

`place-backfill` is a private evidence command for full-library Apple provider
probes. It reads `photos.sqlite`, dedupes exact location/accuracy keys, retries
provider failures, and writes the manifest, attempts, raw successful provider
outputs, and final errors under the crawlkit data dir's
`backfills/place-context-full/apple-ingest` subtree.

Backfill keeps coordinate/index assignments in `identities.json`, including
retired keys, so inserting, removing, or restoring locations cannot transfer or
reset retry histories. Existing runs bootstrap this ledger from `manifest.json`;
that manifest continues to list only the current keys. New keys receive unused
indexes, and retired artifacts stay on disk without contributing to current
summary counts. Coordinates and accuracy retain their stored precision.
Keep the identity ledger with the artifacts: missing or ambiguous identity data
fails before provider calls instead of guessing which location owns attempts.

An evidence write failure stops the current backfill round, cancels pending
attempts, and returns the original write error.

Ctrl-C cancels backfill retry waits promptly. If a command is blocked in a native
call or input read, a second Ctrl-C terminates it.

`eval-card` is an opt-in research harness for prompt/model evaluation. It uses
the built-in version of `prompts/photo-card-v1.md` (or an explicit `--prompt`
file), prepares canonical full-resolution JPEGs
from originals, passes full metadata as a sidecar prompt input, and writes all
private images, metadata, and model responses under the crawlkit data dir's
`evals` subtree. If `--allow-icloud-downloads` is set, PhotoKit may download
missing originals into the crawlkit cache dir's `originals` subtree. `crawl`
does not force iCloud downloads; `classify` does so only with its explicit
`--allow-icloud-downloads` flag and uses temporary bounded previews.

Preparation tries at most three times the requested card limit. Downloaded
originals are limited to 256 MiB each and 512 MiB per run, streamed into owned
temporary cache files and removed after preparation, including on failure.
Existing local originals and older cache files are never deleted by this cleanup.
The summary includes `assets_attempted`; retained JPEGs and metadata remain in
the output directory, while temporary original paths are provenance only.

The eval-card summary is written only after model evidence is saved and its
manifest flush and close succeed. Evidence write failures or cancellation stop
the run before a new summary is written; provider failures remain recorded eval
results and contribute to `model_calls_failed`.

For the source adapters, evidence model and limits of inferred labels, see
[Architecture](docs/architecture.md).
