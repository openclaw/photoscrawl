# Changelog

## Unreleased

## 0.7.1 - 2026-12-22

**Highlights:** An empty `--place` filter could select the whole archive, and an empty `--reservation` ran the ordinary classification queue. Both now fail before photoscrawl reads or changes the archive or queue.

In 0.7.0, neither mistake could trigger a remote upload. `find` only read the archive. With `--local-model`, `classify` could send unintended images to a model on the same Mac over loopback. Remote uploads required a separate `execute-model-upload` command with a reviewed plan, its SHA-256 digest and fresh `--allow-model-upload` consent.

- Reject blank or missing filters, database paths and reservation options before reading or changing an unintended archive or queue. Root and command help now exit successfully.

## 0.7.0 - 2026-12-22

**Highlights:** Remote classification is off by default. When you opt in, photoscrawl removes embedded GPS and XMP metadata before sending selected images. Visible content remains.

- Classify reviewed images through an authenticated HTTPS OpenAI-compatible endpoint with fresh consent and separate evidence per endpoint. Uploads strip embedded photo metadata without re-encoding pixels. Visible details such as street signs still reach the host. Local classification stays unchanged. Thanks @yashiels.

- Every run requires a reviewed `plan-model-upload` plan, its SHA-256 digest and fresh `--allow-model-upload` consent with `execute-model-upload`. Regenerate previews made with 0.6.1. No live provider has been tested.

- Only valid local JPEG and PNG images up to 16 MiB and 16,777,216 pixels each are eligible. Other formats, oversized files and images that cannot be safely stripped and decoded are skipped and never sent. Colour profiles and necessary JPEG orientation are preserved.

- Wait seven days before Dependabot proposes new Go module and GitHub Actions versions.

## 0.6.1 - 2026-12-21

**Highlights:** iCloud downloads and offloads now preserve photo classifications. This release also fixes timeline ordering and daily rankings and includes Go 1.27.5 security fixes.

- Keep classification results, claims, and recovery reservations when only iCloud locality changes; track stable classification input in existing sync state without an archive migration. Thanks @yashiels.

- Keep submillisecond photos in exact timeline order, respect both range boundaries and apply the ranking limit once per local date across time zones. Reject overflowing or nonfinite grouping gaps.

- Reuse time zone lookups within each similar-photo search and day ranking so large sets of photos need fewer calendar conversions.

- Record the actual start time of local classification runs so elapsed time is visible in new archive history.

- Update CrawlKit, SQLite and supporting dependencies, and build with Go 1.27.5 for standard-library security fixes while retaining the Go 1.27.0 and macOS 13 minimums.

- Update SQLite date formatting, Go setup and CodeQL while keeping the Go 1.27.0 and macOS 13 minimums.

## 0.6.0 - 2026-12-09

**Highlights:** Discover new photos without reprocessing existing assets, and recover failed classifications with private cooperating workers.

- Add `crawl --new-only` to discover assets without changing existing metadata, classification, claims, or full-refresh state; thanks @yashiels.

- Add expiring private recovery reservations, cooperating workers and verified cleanup without changing ordinary queue selection; thanks @yashiels.

- Add a private, non-executable upload-plan manifest for explicit remote-model selections without model calls or queue changes; thanks @yashiels.

- Make OpenAI-compatible completion budgets configurable (default 2048), retain typed finish/usage diagnostics, and omit provider error prose; thanks @yashiels.

## 0.5.9 - 2026-12-05

**Highlights:** Remove deleted photos from archive search after PhotoKit confirms they are gone.

- Tombstone archived assets that PhotoKit confirms are no longer in the library, so photos deleted and purged from Recently Deleted leave search; partial enumerations, fallback snapshots, limited access, and failed checks still leave assets live; thanks @mbelinky.

## 0.5.8 - 2026-11-26

**Highlights:** Reject malformed place input and overflowing age filters, with refreshed CrawlKit and Go builds.

- Update CrawlKit to v0.18.0 for canceled SQLite-open and literal-path fixes, retaining the Go 1.27.0 source minimum and Go 1.27.4 build toolchain.

- Reject malformed numeric place input and non-finite accuracy instead of accepting numeric prefixes or silently substituting zero.

- Prefer Go 1.27.4 for builds and native vulnerability scans to fix GO-2026-6859; retain the Go 1.27.0 source compatibility floor.

- Run independent validation gates two at a time after module verification to shorten local and CI checks.
- Reject overflowing day counts in `junk --older-than` instead of wrapping the screenshot age cutoff.

## 0.5.7 - 2026-11-06

**Highlights:** Restore second-interrupt handling and preserve literal SQLite paths.

- Update CrawlKit to v0.17.4 to preserve literal SQLite paths when opening archives, taking snapshots, and checking freshness; reject ambiguous Windows paths.

- Restore signal handling before canceling a command so a quick second interrupt terminates blocked work, while preserving signal-specific cancellation diagnostics.

- Give native CI validation a separate Go cache keyed by its build and workflow inputs so the faster vulnerability scan cannot reserve its cache entry.

- Batch main CodeQL analysis weekly while preserving PR and manual scans.

## 0.5.6 - 2026-10-26

**Highlights:** SQLite lock waits honor context deadlines with CrawlKit v0.17.3 and SQLite 3.54.1.

- Update CrawlKit to v0.17.3 so SQLite lock waits honor context deadlines, with SQLite 3.54.1.

## 0.5.5 - 2026-10-20

**Highlights:** Rebuild with Go 1.27.3 to fix the reachable crypto/x509 certificate-validation vulnerability.

### Security

- Build with Go 1.27.3 to fix the reachable crypto/x509 certificate-validation vulnerability GO-2026-6809 while retaining the Go 1.27.0 minimum.

## 0.5.4 - 2026-10-20

**Highlights:** Refresh SQLite's C runtime while preserving Go compatibility and the macOS 13 minimum.

- Update SQLite's Go C runtime to modernc.org/libc v1.79.0 while retaining the Go 1.27.0 minimum and Go 1.27.2 build toolchain.
- Run native CI and vulnerability checks on Xcode 27 runners, preserving the macOS 13 deployment target and verifying Intel builds under Rosetta.

## 0.5.3 - 2026-10-16

**Highlights:** Refresh shared crawler dependencies and verify fleet-signed release tags before publishing.

- Update CrawlKit to v0.17.0 and the dead-code checker to x/tools v0.52.0 while retaining the Go 1.27.0 minimum and Go 1.27.2 build toolchain.
- Require a fleet-signed annotated release tag, verified against the repository's signing allowlist before publication.
- Add a release workflow dry run that builds, signs, and verifies artifacts without creating tags or publishing.

## 0.5.2 - 2026-10-11

**Highlights:** Builds use Go 1.27.2 to fix reachable standard-library security vulnerabilities.

- Prefer Go 1.27.2 for builds and native vulnerability scans to fix reachable standard-library vulnerabilities, and update x/sys to v0.49.0; retain Go 1.27.0 source compatibility.
- Update the dead-code checker to x/tools v0.51.0 and CI artifact uploads to v7.0.2 while retaining the Go 1.27.0 minimum.

## 0.5.1 - 2026-09-30

**Highlights:** Release binaries target macOS 13, with deployment-target checks before signing.

- Preserve the documented macOS 13 minimum in release binaries by pinning CGO compile and link deployment targets; verify both architectures in CI instead of inheriting the build runner's macOS version.

## 0.5.0 - 2026-09-30

**Highlights:** Incremental crawls and Apple imports skip unchanged work, while routine archive opens avoid full-database copies.

- Make `import-apple` incremental: stage Apple signals, apply only additions, changes and removals, and stream decoded search rows.
- Skip unchanged assets during crawl and refresh asset search rows in one set-based pass instead of a full FTS scan per asset.
- Avoid routine full-archive copies before writable opens: inspect live WAL archives through a read-only connection, retain verified snapshot fallback for rollback journals or recovery and locking errors, and add `status --full-check` for an explicit snapshot-backed integrity check.
- Upgrade archives to schema 6 with indexed observation-FTS row mappings and cleanup indexes, and lease classification work atomically so concurrent classifiers do not duplicate assets or save results after a recrawl changes their input.
- Discover SQLite album membership mappings across Photos model generations, fixing the macOS 27 fallback crawl while rejecting unsupported or ambiguous layouts; thanks @oddm643.
- Retry failed content classifications (stalled iCloud downloads, unparseable model output) after a 7-day cooldown instead of on every pass; changed assets are re-queued immediately.
- Build PhotoKit album memberships once per crawl, reuse status coverage totals, and restrict curation asset and signal reads to the requested candidate population.
- Reuse one verified Photos database snapshot for faces and metadata during each `import-apple` run.
- Update CrawlKit to v0.16.6 to stay current with the shared crawler toolkit.
- Update SQLite to v1.60.1, its libc runtime to v1.77.1, and strftime to v1.1.0 while retaining the Go 1.27.0 minimum.

## 0.4.0 - 2026-09-22

**Highlights:** Find, rank, and curate photos using Apple’s existing signals, with bounded iCloud previews, contact sheets, and advisory sharing checks.

- Import Photos' face eye state, blur, smile, quality, and person kind, its duplicate flags, and its media-analysis blurriness through `import-apple`; missing columns import as null, and Photos' `-1` "not computed" face quality is stored as unknown; thanks @mbelinky.
- Add `people` (named people from live assets only), `find`, `rank`, and `junk` over the imported signals: required-people, date, place, and text filters; best-first ranking with reasons that replaces missing quality signals with their median, grouped by burst, time gap, or day; and screenshot, blurry, eyes-closed, and duplicate candidates with a suggested keeper. Assets with missing or malformed creation dates remain queryable, sort after dated assets in date order, stay out of date-bounded filters and age rules, and form separate time-based groups; thanks @mbelinky.
- Add `sheet` for orientation-correct numbered contact sheets rendered from local files without PhotoKit, `similar` for label-overlap matches outside the seed's own moment that exclude hidden and other ineligible assets before shortlisting, `forgotten` for strong photos in no user or shared album across PhotoKit and SQLite provider encodings, and `share-check`, a privacy gate that requires a well-formed privacy assessment in the saved classifier reply, reads its complete phrases rather than shortened observations, blocks every affirmative sensitive-category occurrence, and fails closed on unclassified photos. Schema 5 adds a visual-label index; upgrade every process that shares an archive together, then run `photoscrawl init`; thanks @mbelinky.
- Classify iCloud-only photos from bounded temporary PhotoKit previews owned by each invocation, leaving the queue row untouched when a run is cancelled with `classify --allow-icloud-downloads`, including assets previously marked unavailable; cancel in-flight preview requests promptly even when PhotoKit never delivers a result, fail a stalled preview download after two minutes instead of hanging the run, retain preview callback values, and wait for bounded archive writers; thanks @mbelinky.
- Keep search-index labels out of detected-face eye-state decisions and preserve named people in keeper suggestions, require review for unknown privacy phrases, ignore nonpositive duplicate groups and auxiliary hashes, exclude ineligible assets from similarity frequencies while preserving small-library matches, and bound contact-sheet memory while propagating cancellation; add synthetic built-CLI regressions and tested archive snapshot recovery.
- Reject malformed JSON selection and exclusion lists, including partial arrays and null or blank entries, instead of silently treating them as line-separated IDs or file paths.
- Cite the matching resource and hash in `neighbors` evidence instead of an unrelated resource, and retain evidence from multiple matches when their neighbor reason is deduplicated.
- Preserve separate `eval-card` results for model names that differ by punctuation or case by using a SHA-256 model key in evidence filenames; the original model name remains in each JSON result.

## 0.3.4 - 2026-09-13

**Highlights:** Place backfills keep their retry identities, timeline queries enforce schema and tombstones, and installed binaries carry the default photo-card prompt.

- Preserve place-backfill retry identities when location ordering changes, keep distinct coordinate/accuracy values separate, and exclude retired artifacts from current summaries.
- Embed the default photo-card prompt for installed binaries, and stop eval runs on model-evidence write failures or cancellation instead of reporting successful completion.
- Enforce archive schema checks and retained tombstones in timeline queries, and preserve UTF-8 character boundaries when truncating model observations and failure reasons.
- Preserve the requesting asset's identity on cached place lookups and render partial place cards without crashing.
- Resolve status paths consistently with archive initialization and report filesystem errors instead of treating them as missing databases.
- Reuse Apple search-category tables and the photo-card local media index, avoiding per-observation allocations and a second Photos package scan.
- Update CrawlKit to v0.16.2, refresh the Nix development inputs, and align the Nix Go toolchain and formatter with the supported Go 1.27 line.

## 0.3.3 - 2026-09-11

**Highlights:** Safer archive updates preserve library bindings and asset identities, and Apple imports avoid a redundant temporary archive copy.

- Scope Apple observation replacement to the selected archived library, including valid empty libraries, and reject ambiguous bindings; thanks @vincentkoc.
- Preserve asset IDs and full native identifiers across evidence-backed PhotoKit/SQLite fallback changes within one library; reject ambiguous historical duplicates without merging or rekeying them; thanks @vincentkoc.
- Reuse one verified private archive snapshot for Apple library-binding and schema checks, reducing duplicate temporary copying during Apple imports; ordinary writable archive opens still require a complete copy; thanks @vincentkoc.
- Reject foreign, unsupported, or hardlinked archive databases before writable access changes schema, permissions, or sidecars, and refuse orphan sidecars beside an uninitialized archive; thanks @vincentkoc.
- Validate the filename SQLite actually opens, including symlinks followed by `..` and trailing whitespace, preserve the selected source during private verification, and reject unstable archive filenames before creating directories; thanks @vincentkoc.
- Read fallback SQLite library metadata from a verified private snapshot without opening the live Photos database; thanks @vincentkoc.
- Bound photo-card preparation attempts and downloaded originals (256 MiB each, 512 MiB per run); enforce the byte limit while streaming and remove owned temporary originals after preparation; thanks @vincentkoc.
- Name the SQLite source in snapshot cancellation errors so an aborted Photos snapshot reports which database it was copying.
- Update CrawlKit to v0.16.1, the SQLite libc runtime to v1.75.7, and x/sys to v0.48.0; preserve the Go 1.27.0 minimum and preferred Go 1.27.1 toolchain, refresh deadcode, govulncheck, and CI artifact uploads, and retry transient advisory-download failures without skipping scans.

## 0.3.2 - 2026-09-05

### Highlights

Original exports now support safe cancellation and protect existing files when an export fails.

- Cancel PhotoKit original exports promptly on Ctrl-C or an opt-in `--timeout`, preserve existing files on failure, and support long destination names; thanks @SebTardif.

## 0.3.1 - 2026-09-05

- Update SQLite to v1.58.0 and prefer Go 1.27.1 for source builds; Go 1.27.0 and macOS 13 remain supported.

## 0.3.0 - 2026-09-01

### Highlights

- Import original camera and EXIF details, Photos edit state, and Apple quality scores as evidence-backed searchable observations.

## 0.2.0 - 2026-09-01

### Highlights

- Import named people and Apple Photos search-index labels into evidence-backed, locally searchable observations.
- Preserve regular, smart, and shared album membership, including nested folder paths and shared-photo source identity.
- Add bounded geotagged timelines, optional unlocated-photo results, and original PhotoKit export for images and videos.

### Data integrity

- Snapshot live Photos and search-index SQLite databases with WAL consistency checks before reading them.
- Refresh Apple-derived observations atomically, fail closed on unknown schemas, and preserve existing archive data when preflight checks fail.
- Keep classified assets out of the crawl queue and retry interrupted metadata tagging.

### Reliability and tooling

- Stop place-backfill promptly on evidence write failures without deadlocking workers or starting the remaining attempts; thanks @SebTardif.
- Cancel place-backfill retry waits on Ctrl-C while preserving second-interrupt termination for blocked commands; thanks @SebTardif.
- Return eval-card manifest flush and close failures before writing its summary; thanks @SebTardif.
- Update to Go 1.26.7, CrawlKit v0.14.7, SQLite v1.57.0, deadcode v0.49.0, and the v7 checkout/setup-go actions; retain CodeQL's supported Go toolchain.
- Update Go dependencies, including `go-isatty` v0.0.24 and `x/sys` v0.47.0.
- Require macOS 13 Ventura or later with the update to Go 1.27.0 and CrawlKit v0.14.8.
- Standardize the Makefile's build, check, snapshot, and fail-closed release targets across the crawler repositories.
- Publish the project under the MIT License.

## 0.1.0 - 2026-07-18

### Highlights

- Debut a local-first, read-only Apple Photos crawler that builds an evidence-backed SQLite archive from PhotoKit metadata and a snapshot-safe Photos database fallback.
- Add metadata classification, evidence-linked search and neighbors, Apple place context, and opt-in local multimodal classification through loopback-only Ollama and OpenAI-compatible endpoints, with thanks to @mbelinky.
- Add a private photo-card evaluation harness with bounded original caching, canonical image rendering, tracked prompts, and explicit iCloud-download consent.

### Data integrity

- Preserve explicit asset and resource deletions as durable tombstones through lossless schema migration and merge-only crawls; missing snapshot rows never imply deletion.
- Keep runtime paths on current CrawlKit platform directories and reject unrelated or newer archive schemas without mutating them.

### Release engineering

- Ship Darwin amd64 and arm64 archives from a native macOS GoReleaser build because PhotoKit, CoreLocation, MapKit, CoreImage, CoreGraphics, and ImageIO require Objective-C/CGO framework bridges.
- Add tag-stamped version reporting and the unified Foundation-signed, notarized release pipeline.
- Update CrawlKit to v0.14.3, modernc SQLite to v1.54.0, and Go to 1.26.5.
