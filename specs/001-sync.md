# One-way album sync

## Source and media

- Dispatch classic `https://www.icloud.com/sharedalbum/#…` URLs to Shared Streams and `https://photos.icloud.com/shared/album/…` URLs to anonymous CloudKit. Apple credentials are unnecessary.
- Read and validate the full Classic inventory and its rendition checksums before comparing with Immich. Preview and unchanged syncs need no signed links. Resolve up to 25 items per request for current downloads, wait at least 500 ms between requests, and checkpoint each batch before requesting the next.
- An Apple HTTP 429 or 509 pauses requests for that source until the supplied `Retry-After` time. Without a usable header, wait 10 minutes, double on consecutive throttles, and cap local backoff at one hour with jitter. Save the deadline separately from media state so it survives restarts and applies to preview, manual sync, and scheduled sync. Skipped attempts do not extend it. Continue other albums and reuse completed work on the next eligible run.
- A successful CloudKit read requires an anonymous token and zone, terminal pagination, and resolution of live asset records to masters and selected resources. The zone change feed may provide a full inventory when the query index is unavailable. A full feed starts without a prior sync token and applies tombstones in order.
- Explicit empty inventories are valid. Missing records, unresolved assets, repeated cursors, truncation, expired or private shares, and malformed responses fail the read and block removals.
- Prefer original resources when available, then the best suitable rendition by format and resolution. Preserve photos and standalone videos. Pair only motion resources identified by the source with their stills. Report a missing companion and import the still when the source identifies the Live Photo.
- Upload motion before its still and pass the motion ID as `livePhotoVideoId`. Confirm a duplicate is compatible before reuse. Preserve existing links, and report incompatible duplicates. Retry interrupted transfers and reuse completed work.

## State and reconciliation

- Persist source IDs, source fingerprints, Immich asset and album IDs, membership ownership, run history, and resumable progress in SQLite. Store a SHA-256 hash of each complete album snapshot with items ordered by source ID and short-lived URLs excluded.
- Use the configured ID as the managed album identity. Name the album using the configured global prefix and album name, with one space between them. The prefix defaults to `[iCloud]`. An empty prefix uses the album name by itself. Prefix changes rename existing managed albums on their next sync, retaining their IDs and memberships. Put a source note and a stable marker in the description. Recover interrupted creation using the marker. An existing album with the same name alone does not establish identity. Source notes omit bearer-style album tokens.
- When `PUBLIC_ORIGIN` or `public_origin` is set at startup, add a copyable dashboard URL targeting the matching album card to managed Immich album descriptions. Update or remove that managed line on the next sync after restarting with a changed or cleared origin. Preserve other description text and the ownership marker. Skip the update when the description already matches.
- Read current Immich membership on every run, including unchanged snapshots. Repair missing memberships and leave existing asset tags intact.
- Persist a separate hash of the sorted Immich membership IDs. Compare source entries to Immich through the saved source-to-asset mapping. Neither hash authorizes a removal.
- When both hashes match the previous observation, skip reconciliation only if the saved mappings cover the complete source, the mapped assets are still members, and no pending updates or removals exist.
- Use Apple's advertised rendition fingerprints to reuse a verified asset before downloading. Match the primary and motion renditions and their media roles. Reuse the existing Immich ID when the membership can be repaired. Compute Immich's byte checksum only for content that actually needs to be downloaded.
- Bind recorded sync state to the source link identity. Reject a reused configuration ID with a different source. A replacement link creates a new ID and leaves the previous album and history intact.
- Default to `keep`. In `mirror`, detach vanished memberships only after two consecutive complete sync reads observe their absence. An incomplete read cannot authorize a removal. Preview never counts as a sync read.
- Detach only memberships this tool attached, and only when no retained source entry references the asset. Attach replacement media before detaching superseded managed memberships. Use the album membership API for all detaches so media remains in the library. If ownership cannot be established after a crash, preserve the membership.
- A dashboard stop cancels further work on the active sync. Keep completed uploads and recorded memberships. Record the stopped result and resume reconciliation normally on the next run.

## Acceptance

- Fixtures cover both URL formats, album moves, pagination and truncation, expired links, empty and incomplete inventories, stable hashes, Live Photo pairing, and the still-only case.
- Verify zero Classic link requests during preview or an unchanged run, at most 25 download candidates per link request, and reuse of completed memberships after a throttled batch. Verify that throttling blocks removals, persists the deadline, and prevents requests from any run while the source is cooling down.
- Reconciliation tests cover interruption and retry, duplicate reuse and incompatibility, membership repair with unchanged hashes, preview, both removal modes, shared references, and replacement ordering.
- Verify that unchanged renditions, shared renditions, and membership repairs avoid media downloads. Verify that a changed source cannot detach memberships inherited from another album.
- Verify that changing or clearing the prefix renames the same Immich album without uploading media again.
- Verify backlink creation, updating an existing album with unchanged media, changes to the origin, removal when it is cleared, and preservation of user notes and the ownership marker. Preview reports backlink changes without writing to Immich.
- Verify that Preview reports the current and proposed names of an existing managed album when it would be renamed, including when there are no media changes. Preview leaves its name and saved sync state intact.
- Controlled live albums establish the actual resources visible through both public link formats.

## Protocol references

- [Classic Go rendition client](https://pkg.go.dev/github.com/Smiduweorc/monarchButterflyIcloud)
- [Classic Shared Streams implementation](https://github.com/llun/blog/blob/master/libs/apple/webstream.ts)
- [CloudKit enumeration and resource fields](https://github.com/jacob-booth/media-pull/blob/main/src/Providers/iCloudPublicAlbum.ps1)
- [Two-format downloader and zone feed](https://github.com/Dillonmartine/Frameo-IcloudSync/blob/main/sync.py)
- [Immich v3.4.2 OpenAPI](https://github.com/immich-app/immich/blob/v3.4.2/open-api/immich-openapi-specs.json)
