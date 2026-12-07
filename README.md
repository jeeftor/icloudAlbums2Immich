# iCloud Albums to Immich

Automatically copy public iCloud Shared Albums into Immich. Import photos and standalone videos, link Live Photo motion when Apple provides it, and choose whether to keep or detach photos that disappear from the source. Manage syncs from a browser dashboard or the command line.

## Docker quick start

You need Docker with the Compose plugin, a running Immich instance, and an authenticated HTTPS reverse proxy on a Docker network. Use a public iCloud Shared Album link that opens in a private browser window without an Apple sign-in.

1. Clone the feature branch and copy the examples.

   ```sh
   git clone --branch feature/initial-sync https://github.com/jeeftor/icloudAlbums2Immich.git
   cd icloudAlbums2Immich
   cp compose.example.yml compose.yml
   cp config.example.yml config.yml
   cp .env.example .env
   ```

2. In `config.yml`, set `immich_url` to an address reachable from the container, `public_origin` to your dashboard’s exact HTTPS origin, and replace the sample album URL. Use an Immich API key with `album.read`, `album.create`, `album.update`, `albumAsset.create`, `albumAsset.delete`, `asset.read`, `asset.upload`, and `asset.update` permissions. Put the key in `.env` as `IMMICH_API_KEY`.

3. In `.env`, set `PROXY_NETWORK` to the Docker network your reverse proxy already joins. Configure the proxy to forward your dashboard hostname to `http://icloud-albums:8080` and enforce authentication. Compose publishes no host port.

4. Build and start from this checkout.

   ```sh
   docker compose up -d --build
   docker compose logs --tail=50 icloud-albums
   ```

   Open your dashboard URL, click **Preview**, and review the proposed changes. Click **Sync Now** to apply them. Scheduled syncs run hourly by default. Set `sync_interval: 0` to disable automatic runs.

The named `sync-data` volume keeps SQLite state across container restarts and upgrades. The image runs as UID and GID `65532` on Linux amd64 and arm64. On Linux, make sure that UID can read your bind-mounted `config.yml` and write to `/data` if you mount a host directory there.

### Use a published image

When the release image is available, set `ICLOUD_SYNC_IMAGE=ghcr.io/jeeftor/icloudalbums2immich:v1.0.0` in `.env`. Pull and start it with:

```sh
docker compose up -d --no-build --pull always
```

## Add more albums

Put one entry per public link under `albums` in `config.yml`. You can mix both link formats.

```yaml
albums:
  - id: family
    name: Family
    url: "https://www.icloud.com/sharedalbum/#REPLACE_WITH_FAMILY_TOKEN"
    mode: keep
  - id: trips
    name: Trips
    url: "https://photos.icloud.com/shared/album/REPLACE_WITH_TRIPS_TOKEN"
    mode: mirror
```

Set each `id` once and keep it stable. The configured `name` becomes the Immich album name with the `[iCloud]` prefix. Change `name` to rename the existing album on the next sync. Restart the service after editing configuration with `docker compose restart icloud-albums`.

- **keep**, the default, retains memberships for photos and videos that disappear from the source.
- **mirror** waits for two complete reads before detaching a vanished membership created by the sync. Manually added memberships and the underlying Immich library assets are preserved. Private, expired, or incomplete source reads block detachment.

### Configure with environment variables

Set `ALBUMS_JSON` to a JSON array with the same `id`, `name`, `url`, and optional `mode` fields. In Compose, add `ALBUMS_JSON: ${ALBUMS_JSON}` under the service’s `environment` section if you use this method. A value in `.env` must be forwarded to the container through Compose. When set, it replaces the entire YAML album list.

| YAML key | Environment override | Default |
| --- | --- | --- |
| `immich_url` | `IMMICH_URL` | Required |
| `data_dir` | `DATA_DIR` | `/data` |
| `port` | `PORT` | `8080` |
| `sync_interval` | `SYNC_INTERVAL` | `1h` |
| `public_origin` | `PUBLIC_ORIGIN` | Origin derived from the request |
| `albums` | `ALBUMS_JSON` | Required list |

Keep API keys and full album links out of version control. The sample files use placeholders. Local `.env`, `config.yml`, and `compose.yml` are Git-ignored.

## Run from the command line

```sh
make build
export DATA_DIR="$PWD/data"
bin/icloudAlbums2Immich --config config.yml sync --dry-run
bin/icloudAlbums2Immich --config config.yml sync --album family
bin/icloudAlbums2Immich --config config.yml serve
```

Export `IMMICH_API_KEY` before running the binary directly. Docker Compose loads the value from `.env` and forwards it to the container. Preview leaves Immich and sync state untouched.

## Verification and release

`make check` runs local fixture tests, which need no iCloud access. GitHub CI also runs both scratch images. The live workflow downloads sample media, syncs it against a disposable Immich v3.4.2, and checks repeat sync and mirror detachment.

Set the unlisted test links as environment secrets in GitHub’s `live-acceptance` environment. Use `ICLOUD_CLASSIC_ALBUM_URL` for a classic link and `ICLOUD_CLOUDKIT_ALBUM_URL` for an upgraded link. Include a still photo, a standalone movie, and a Live Photo in each controlled album. Once the workflow is on the default branch, you can run **Live Apple album checks** manually from the Actions tab.

The controlled classic album exposed a photo and a standalone movie. The controlled CloudKit album exposed a standalone movie and a Live Photo with separate still and motion resources. Both formats passed upload, repeat sync, and mirror detachment against Immich v3.4.2. The live workflow also checks playback in Immich’s web viewer when a test album exposes motion. See the [release checklist](specs/003-configuration-and-release.md).
