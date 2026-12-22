# photoscrawl Architecture

## Decision

Build `photoscrawl` as a standalone OpenClaw/crawlkit Go crawler. It owns the
Apple Photos schema, local classification policy, privacy policy, and query
surface. `crawlkit` owns reusable mechanics only.

## Source Strategy

`crawl` uses PhotoKit to enumerate the active system library. If PhotoKit fails,
the SQLite provider reads a verified private snapshot of the selected library.
`--provider sqlite` selects that path directly. The source database never opens
in SQLite. Only the private copy can undergo recovery.

`import-apple` imports existing Apple analysis from private snapshots.
Each adapter checks required columns and records the source of its evidence.

## Ingestion Model

The crawler has two stages:

- `crawl`: enumerate assets and cheap metadata for all assets.
- `classify`: add metadata observations and optionally classify local images or
  opt-in PhotoKit previews through a resumable queue. Video content classification
  is future work.

`crawl` may record paths to files that already exist inside the Photos library
package, such as derivatives, renders, or originals. It must not export media,
write to Photos, or trigger iCloud downloads.

The opt-in `eval-card --allow-icloud-downloads` flow downloads
originals. It prepares at most three times the requested sample size and limits
new originals to 256 MiB each and 512 MiB per run, removing owned temporary
originals after preparation. It builds one local media index per run and reuses
it for snapshot metadata and original selection.

`classify --local-model MODEL --allow-icloud-downloads` downloads temporary
PhotoKit previews at a default maximum dimension of 1600 pixels. Each invocation
owns its preview directory and removes it after classification. Downloads have
a two-minute timeout; cancellation leaves the queue row available for retry.
Classifiers claim one queue row at a time with an expiring lease, perform model
inference outside write transactions, and save results only while the claim and
crawl-input fingerprint still match. A recrawl clears the old claim and queues
the changed input; abandoned claims become eligible again after lease expiry.
The explicit `export` command can also download a selected original through
PhotoKit to the requested output directory.

## Classification

`classify` applies metadata rules and can send images to a local multimodal
model. The archive keeps model observations with a model ID, prompt version,
evidence reference and normalized terms. Labels remain candidates. Native
Vision/Core ML OCR, barcode detection and face embeddings are future work.

`plan-model-upload` writes a private version 2 preview without contacting the
host. Planning and execution use the same pure Go JPEG and PNG parsers.
They strip photo metadata in memory, preserve compressed pixels and colour
profiles, and rebuild JPEG EXIF only for non-default orientation. Both the
source and upload sizes and SHA-256 digests are bound to the preview and
recorded in the private archive. Unparseable images stay unavailable.

Only `execute-model-upload` can send the prepared bytes, with a matching
preview digest, fresh upload consent and a named environment or protected
file token. It revalidates both byte sequences and posts the checked upload
buffer to the planned HTTPS endpoint. Visible details such as street signs
remain. It bypasses proxies and never follows redirects.

Each attempted image has a private `model_run` entry before network I/O.
The HTTP write callback is recorded independently of classification. It can
precede a failed flush. A completed write with a valid response records
transmission. Otherwise the archive keeps the resource identity and leaves
delivery unconfirmed.
Only validated completions for still-current inputs replace observations and
search terms for that endpoint and model. Remote work never claims or updates
the local queue. The separate `eval-card` harness can send rendered images and
metadata to an explicitly configured provider.

## Location and identity

The archive stores raw GPS observations. `place-context` and `place-backfill`
send coordinates to Apple and store derived evidence separately. A nearby
business may be unrelated to the photo. Apple person labels and face
observations likewise retain their provenance. The archive does not assign
canonical identities, relationships, trips or events.

## Query model

`status` reports archive health and coverage. `search` uses full-text indexes.
`find`, `rank`, `similar` and `forgotten` use archived signals to select photos.
`timeline` returns capture observations in an explicit time range.
`open` and `evidence` expose the underlying records.

`neighbors` explains links using shared albums, bursts, resource hashes,
timestamps, raw GPS or observation labels. Each result identifies the method
and supporting evidence.
