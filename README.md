# iCloud Albums to Immich

Sync a public iCloud Shared Album into an Immich album. The tool reads classic Shared Streams links and newer CloudKit links anonymously. It uploads photos and standalone videos and links Live Photo motion when Apple exposes it. Live Photos with an identified but unavailable motion resource import as stills with a warning.

## Configure and run

Copy `config.example.yml` to `config.yml`, set the Immich URL and your albums, and provide `IMMICH_API_KEY` through your environment. Use your Immich account key with album read, create, update, add and remove permissions, plus asset read, upload and update and metadata search permissions. The configured ID determines album identity. Keep it stable when you rename an album.

```sh
make
make build
bin/icloudAlbums2Immich --config config.yml sync --dry-run
bin/icloudAlbums2Immich --config config.yml sync --album family
bin/icloudAlbums2Immich --config config.yml serve
```

| YAML key | Environment override | Default |
| --- | --- | --- |
| `immich_url` | `IMMICH_URL` | Required |
| `data_dir` | `DATA_DIR` | `/data` |
| `port` | `PORT` | `8080` |
| `sync_interval` | `SYNC_INTERVAL` | `1h`, or use `0` to disable |
| `public_origin` | `PUBLIC_ORIGIN` | Origin derived from the request |
| `albums` | `ALBUMS_JSON` | Required list of album objects |

Set `DATA_DIR` to a writable directory for a local run. Keep your full links and API key out of version control. Each album needs an `id`, `name`, and `url`. If you set `ALBUMS_JSON`, its array replaces the YAML album list.

The default `keep` mode retains vanished items. In `mirror`, two complete sync observations of an absent item permit detaching only the membership the tool added. Failed or incomplete source reads block detachment. Immich library assets and manually added memberships remain in place. Updates attach the replacement before retiring the old membership.

## Dashboard and Docker

Serve the dashboard behind your authenticated HTTPS reverse proxy. Set `public_origin` to the external origin, without a trailing slash. The browser sends same-origin POSTs for Preview and Sync Now. Preview reads both systems without writing state or applying changes.

Copy `compose.example.yml` to `compose.yml` and configure your existing proxy network name through `PROXY_NETWORK`, which defaults to `proxy`. Set the proxy upstream to `icloud-albums:8080`. The example publishes no host port. The additional network gives the service outbound access.

The Docker image runs as UID and GID 65532 on Linux amd64 and arm64. Use a named volume for `/data`. If you use a bind mount, make it writable by UID 65532. The Compose example points at the planned v0.1.0 release image. For development, run `make image` and set its image to `icloudalbums2immich:dev`.

## Verification and release

Run `make check` for local fixture checks. These need no iCloud access or service credentials. The live Apple workflow runs on GitHub-hosted workers and uses the `live-acceptance` environment. Add `ICLOUD_CLASSIC_ALBUM_URL` and `ICLOUD_CLOUDKIT_ALBUM_URL` as environment secrets. Test albums should include a regular still, a standalone movie, and a Live Photo. The workflow tests each configured URL and reports which resource roles were downloadable.

The release checklist is in [the configuration and release spec](specs/003-configuration-and-release.md). Immich v3.4.2 is the acceptance target.
