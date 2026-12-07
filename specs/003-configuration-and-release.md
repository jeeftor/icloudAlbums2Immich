# Configuration and release

- Build a single Go binary using Cobra, Viper, and slog. Provide `sync [--album ID] [--dry-run]` and `serve`. Each YAML album requires a distinct ID, name, and supported public URL. An explicit `ALBUMS_JSON` replaces the YAML album list. Load the Immich API key from `IMMICH_API_KEY`.
- The HTTP port defaults to 8080. The interval defaults to one hour. Store SQLite and temporary transfer files under the configured data directory, which defaults to `/data`.
- The final Docker stage is `scratch`. Use a statically built Go binary with `CGO_ENABLED=0` and modernc SQLite. Copy the HTTPS trust bundle. Run directly as a non-root user with writable `/data`.
- The Compose example builds the local image from a checkout by default and can select a published image through `ICLOUD_SYNC_IMAGE`. It joins the reverse proxy network without publishing a host port and provides outbound connectivity. Plain `make` prints available targets.

## Acceptance

- Verify tests, vet, formatting, and static Linux amd64 and arm64 builds. Run both images as non-root and confirm fresh-volume writes, DNS, certificate-validated HTTPS, and state retention across restart.
- Validate the example Compose file for both a checkout build and a published-image deployment. Document the setup, reverse proxy, first preview, and album configuration.
- Use Immich v3.4.2 and one controlled public album of each link format. Verify Live Photo playback where motion is exposed, a repeat run without duplicate work, and album detachment with the media still in the library. Record actual resources exposed by each format.
- A manually dispatched GitHub Actions check reads the unlisted public URLs from the `live-acceptance` environment secrets `ICLOUD_CLASSIC_ALBUM_URL` and `ICLOUD_CLOUDKIT_ALBUM_URL`. It checks each configured Apple inventory and downloads sample resources without publishing URLs or media. The initial feature branch can also run this check when the Apple adapters change, before manual dispatch becomes available on the default branch. Fixture-based pull request checks require no secrets.
- The live workflow uses a disposable Immich v3.4.2 instance to verify upload, repeat sync, and mirror detachment on a sample of the controlled album. Before release, verify that the Immich web viewer presents and plays decoded frames for an imported Live Photo. The runner does not publish screenshots or test media.
- After acceptance passes, publish v1.0.0 from the public MIT-licensed `jeeftor/icloudAlbums2Immich` repository and publish Linux amd64 and arm64 images to GitHub Container Registry.
