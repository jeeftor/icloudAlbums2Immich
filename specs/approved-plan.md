# iCloud Shared Albums to Immich

Build a one-way Go sync tool for both public iCloud Shared Album link formats, with a CLI, a browser dashboard, and a `scratch` Docker image.

## Spec-first workflow

Write these Markdown specs before application code:

| Spec | What it defines |
| --- | --- |
| `./specs/001-sync.md` | Source adapters, media selection, Live Photo pairing, album identity, persistent state, and reconciliation |
| `./specs/002-dashboard.md` | Status and history, Preview, Sync Now, scheduling, and reverse proxy access |
| `./specs/003-configuration-and-release.md` | CLI, configuration, Docker image, compatibility, and release checks |

Add a **Spec-first changes** section to `AGENTS.md`. Every pull request must identify the spec it affects or state that existing requirements still hold. When behavior, interfaces, configuration, or operational guarantees change, update or add the relevant spec and its acceptance criteria before changing the code. For a refactor or a bug fix that restores specified behavior, cite the existing requirement and say how you verified it.

## Sync behavior

- Support classic `www.icloud.com/sharedalbum/#…` links through Shared Streams and newer `photos.icloud.com/shared/album/…` links through CloudKit. Each adapter must verify that it finished enumerating the album before reporting removals. [Apple Shared Albums documentation](https://support.apple.com/en-gb/108314), [Shared Streams implementation](https://github.com/llun/blog/blob/master/libs/apple/webstream.ts), [CloudKit implementation](https://github.com/jacob-booth/media-pull/blob/main/src/Providers/iCloudPublicAlbum.ps1)
- Import photos and standalone videos at the best quality Apple exposes. Upload Live Photo motion clips first, then link them to their stills using Immich’s `livePhotoVideoId`. If Apple identifies a Live Photo and exposes only the still, import it and report the missing motion. Retry failed transfers and report incompatible duplicates while preserving existing Live Photo links. [Immich upload implementation](https://github.com/immich-app/immich/blob/v3.4.2/server/src/services/asset-media.service.ts)
- Persist a SHA-256 hash for each complete album snapshot in SQLite, plus source IDs, media fingerprints, Immich IDs, membership ownership, and progress. Exclude temporary download URLs from the hash. Check Immich membership even when the source hash matches so interrupted runs can resume and missing memberships can be repaired.
- Name managed albums `[iCloud] <configured name>` and add a source note and stable marker to the description. Recover interrupted album creation using the marker and saved ID. Leave asset tags intact. [Immich album schema](https://github.com/immich-app/immich/blob/v3.4.2/server/src/dtos/album.dto.ts)
- Default to `keep`. Per-album `mirror` detaches a vanished item after two consecutive complete sync reads confirm its absence. Preserve manually added memberships and assets still referenced by another source item in the same album. Attach updated media before detaching the old managed membership. All detached assets remain in the Immich library. Block removals when the source is private, expired, malformed, or incomplete.

## CLI, dashboard, and Docker

- Ship one Go binary using Cobra, Viper, and `slog`. Provide `sync [--album ID] [--dry-run]` and `serve`. Read albums from YAML or a JSON environment variable that replaces the YAML album list when set. Require an ID, name, and public URL per album. Read the Immich API key from the environment.
- Show per-album status, photo and video counts including Live Photos, last and next run, recent results, and errors. Preview leaves Immich and sync state untouched. Sync Now and scheduled runs share one worker. Automatic sync defaults to hourly, and `0` disables it.
- Serve HTTP on a configurable port, defaulting to `8080`. Your reverse proxy handles authentication, HTTPS, and access. The Compose example joins the proxy’s network without publishing a host port and retains outbound access to iCloud and Immich. Browser actions require same-origin POSTs.
- Use a multi-stage Docker build with `FROM scratch` as the final stage for Linux `amd64` and `arm64`. Build a static binary with `CGO_ENABLED=0` and `modernc.org/sqlite`, embed the dashboard, and copy in the HTTPS root certificates. Run the binary directly as a non-root user with a writable `/data` volume for SQLite and temporary downloads. Keep plain `make` as help. [Docker base images](https://docs.docker.com/build/building/base-images/), [SQLite driver documentation](https://pkg.go.dev/modernc.org/sqlite#section-documentation)

## Verification and release

- Test both source formats, pagination, expired links, incomplete and empty albums, hash stability, Live Photo pairing, retries after interruption, duplicate reuse, update ordering, preview behavior, and both removal modes. Test dashboard actions and scheduling.
- Smoke-test both image architectures from `scratch`. Verify the non-root process can write to a fresh volume, resolve hosts, make certificate-validated HTTPS requests, and retain state across a restart.
- Use Immich `v3.4.2` for integration acceptance. Sync one controlled public album of each format, verify playback and a repeat run without duplicate work, and confirm album removal leaves the media in the library. Document the Live Photo resources each format actually exposes. After acceptance passes, publish `v0.1.0` in the public MIT-licensed `jeeftor/icloudAlbums2Immich` repository and publish its image to GitHub Container Registry. [Immich v3.4.2](https://github.com/immich-app/immich/releases/tag/v3.4.2)
