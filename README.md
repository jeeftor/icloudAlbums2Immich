# iCloud Albums to Immich

Automatically copy public iCloud Shared Albums into Immich. Import photos and standalone videos, link Live Photo motion when Apple provides it, and choose whether to keep or detach photos that disappear from the source. Manage syncs from a browser dashboard or the command line.

![Dashboard showing two example albums, their media counts, and the Preview and Sync Now buttons](docs/images/dashboard.png)

*The dashboard shows example albums and simulated sync history.*

## Docker quick start

You need Docker with the Compose plugin, a running Immich instance, and an authenticated HTTPS reverse proxy on a Docker network. Use a public iCloud Shared Album link that opens in a private browser window without an Apple sign-in.

1. Clone the repository and copy the examples.

   ```sh
   git clone https://github.com/jeeftor/icloudAlbums2Immich.git
   cd icloudAlbums2Immich
   cp compose.example.yml compose.yml
   cp .env.example .env
   mkdir -p config
   ```

2. In `.env`, set `IMMICH_URL` to an address reachable from the container, `PUBLIC_ORIGIN` to your dashboard’s exact HTTPS origin, and `IMMICH_API_KEY` to your Immich API key. The key needs `album.read`, `album.create`, `album.update`, `albumAsset.create`, `albumAsset.delete`, `asset.read`, and `asset.upload` permissions.

3. In `.env`, set `PROXY_NETWORK` to the Docker network your reverse proxy already joins. Configure the proxy to forward your dashboard hostname to `http://icloud-albums:8080` and enforce authentication. Compose publishes no host port.

4. On Linux, give the image’s UID and GID access to the mounted configuration directory. Then build and start from this checkout.

   ```sh
   sudo chown 65532:65532 config
   docker compose up -d --build
   docker compose logs --tail=50 icloud-albums
   ```

   On first startup the app creates `config/config.yml` from defaults and the environment. Open your dashboard URL and go to **Configuration → Add album**. Then use **Preview sync** on the dashboard to see the proposed changes and **Sync now** to apply them. Scheduled syncs run hourly by default. Set the interval to `0` to disable automatic runs. The page footer shows the running version.

   ![Add album form with fields for the name, public iCloud album link, and sync mode](docs/images/add-album.png)

The named `sync-data` volume keeps SQLite state across container restarts and upgrades. You can use a per-service bind mount such as `${CONFIG_DIR}/icloud-albums:/config` in a shared Compose stack. The config directory and the named state volume have distinct paths.

### Upgrade from the original file mount

Copy your existing `config.yml` to `config/config.yml`, preserve the album IDs, and give UID `65532` write access to the directory and file. Keep the existing `sync-data` volume. Update Compose to mount the directory at `/config` and pass `--config /config/config.yml`. Deployments that keep a read-only config file can still use the dashboard and sync.

### Use a published image

To deploy the published image with the configuration editor, set `ICLOUD_SYNC_IMAGE=ghcr.io/jeeftor/icloudalbums2immich:v1.11.0` in `.env`, then pull and start it.

```sh
docker compose up -d --no-build --pull always
```

The first dashboard startup entry in `docker compose logs icloud-albums` shows the running build as `version=...`.

## Add more albums

Use **Configuration** to add, rename, edit, or remove albums. The app saves changes to `/config/config.yml` and uses them for the next run. You can also edit the `albums` list directly in the mounted file. You can mix both link formats.

Use **Open in iCloud** on either page to browse the album in Apple's gallery. Each page identifies Classic and CloudKit links, and the dashboard shows the planned Immich album name. In Configuration, expand **Show saved link** to copy the full share URL. **Preview sync** checks iCloud and Immich and shows the changes the next sync would make. The album card labels the inventory counts separately from the last sync result.

Set **Immich web URL** in Configuration to the address you use in a browser. Once the sync knows the destination album ID, the dashboard shows **Open in Immich**. Keep `IMMICH_URL` set to the address the sync container uses for API requests.

With **Dashboard origin** (`PUBLIC_ORIGIN` or `public_origin`) set, the next sync adds a copyable URL to the Immich album description. It opens the matching card in the sync dashboard. Immich displays descriptions as plain text. The app updates its own backlink line and preserves your other notes.

The dashboard shows the active stage and elapsed time, plus a progress bar, percentage, and item counts for stages that measure completed items. A single-album run reports progress inside its card, and a batch shows the current album above the list. **Stop sync** cancels the active run and keeps completed work. Open **Logs** to review finished and stopped runs, counts, and errors.

Classic previews compare the inventory without fetching temporary download links. Sync requests links in paced batches for media it still needs to download and saves progress as each item finishes. On HTTP 429 or 509, the album card shows the next eligible retry time. Manual and scheduled runs honor the saved cooldown, and the next eligible sync reuses completed work.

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

The editor assigns IDs to new albums. Keep each `id` stable when renaming an existing album. In **Configuration**, set the album name prefix or leave it blank to use the name by itself. The default is `[iCloud]`. Changes to the name or prefix rename the existing Immich album on its next sync. Preview shows the current and proposed names even when the media stays the same. A replacement public link with a different source gets a new ID. Removing an entry from Configuration stops future syncs and preserves the previous Immich album, media, and history.

- **keep**, the default, retains memberships for photos and videos that disappear from the source.
- **mirror** waits for two complete reads before detaching a vanished membership created by the sync. Manually added memberships and the underlying Immich library assets are preserved. Private, expired, or incomplete source reads block detachment.

Sync fingerprints the source inventory and Immich membership independently. It uses saved source-to-asset mappings to decide which memberships to repair or detach. Unchanged Apple rendition fingerprints let it reuse previously verified assets without downloading them again. New content gets a byte checksum for Immich duplicate detection.

### Configure with environment variables

Environment values override saved values. The **Effective configuration** panel shows the source and editability of each setting. The current Compose example forwards the supported variables when supplied. Set `ALBUMS_JSON` to an array with the same fields to replace and lock the entire album list. Removing an override makes the saved value effective again. Edit startup settings such as the listener, public origin, Immich destination, or state directory in the mounted YAML file and restart the container.

| YAML key | Environment override | Default |
| --- | --- | --- |
| `immich_url` | `IMMICH_URL` | Required |
| `immich_public_url` | `IMMICH_PUBLIC_URL` | Blank, hides destination links |
| `data_dir` | `DATA_DIR` | `/data` |
| `port` | `PORT` | `8080` |
| `sync_interval` | `SYNC_INTERVAL` | `1h` |
| `album_prefix` | `ALBUM_PREFIX` | `[iCloud]` |
| `public_origin` | `PUBLIC_ORIGIN` | Origin derived from the request |
| `albums` | `ALBUMS_JSON` | Empty list during setup |

An explicit `ALBUM_PREFIX=` removes the prefix and locks the setting in the editor.

Keep API keys and full album links out of version control. Local `.env`, `config/`, `config.yml`, and `compose.yml` are Git-ignored. Back up your mounted configuration directory with the state volume.

## Configuration REST API

Use the authenticated reverse proxy for these routes. Open **View JSON** in Configuration or request `GET /api/config` to see the effective configuration. Send the current `ETag` from that response in `If-Match` for each write. Read responses omit share URLs and credentials. Write bodies use `application/json`. A stale revision returns `412`, and an environment-owned setting returns `409`.

| Request | Operation |
| --- | --- |
| `GET /api/config` | Read effective settings, provenance, and album summaries |
| `PATCH /api/config` | Update `sync_interval`, `album_prefix`, or `immich_public_url` |
| `GET /api/albums` | List albums |
| `GET /api/albums/{id}` | Read an album summary |
| `POST /api/albums` | Create an album with `name`, `url`, and optional `mode` |
| `PATCH /api/albums/{id}` | Change supplied album fields |
| `DELETE /api/albums/{id}` | Stop managing the album |

A missing or blank URL in an update preserves the existing link. The mutation response returns the active ID, which changes when you replace the source.

## Telegram notifications

The bot sends a message when a sync changes the Immich album, encounters a failure, or recovers. An Apple rate limit sends one notice per cooldown with the next eligible retry time. Messages include saved counts and a dashboard link when `PUBLIC_ORIGIN` is configured. Previews, stopped runs, and routine no-change runs stay quiet.

1. Create a dedicated bot with [BotFather](https://t.me/BotFather) using `/newbot`. Open a private chat with the new bot and send `/start`. [Telegram setup guide](https://core.telegram.org/bots/tutorial)
2. Get the chat ID. Run this in a terminal and paste the bot token at the hidden prompt. It prints the ID of the newest private chat message. [Telegram `getUpdates`](https://core.telegram.org/bots/api#getupdates)

   ```sh
   python3 - <<'PY'
   import getpass
   import json
   import urllib.error
   import urllib.request

   token = getpass.getpass("Bot token: ").strip()
   try:
       with urllib.request.urlopen(f"https://api.telegram.org/bot{token}/getUpdates", timeout=15) as response:
           updates = json.load(response).get("result", [])
   except urllib.error.HTTPError as error:
       raise SystemExit(f"Telegram returned HTTP {error.code}") from None
   except (OSError, ValueError):
       raise SystemExit("Could not read Telegram updates") from None

   for update in reversed(updates):
       chat = update.get("message", {}).get("chat", {})
       if chat.get("type") == "private":
           print(chat["id"])
           break
   else:
       raise SystemExit("Send /start to your bot, then run this again.")
   PY
   ```

3. Set both values in your deployment’s `.env` file. Keep this file private.

   ```dotenv
   TELEGRAM_BOT_TOKEN=replace-with-your-bot-token
   TELEGRAM_CHAT_ID=123456789
   ```

4. The sample Compose file forwards both variables. If you maintain your own Compose file, add `TELEGRAM_BOT_TOKEN` and `TELEGRAM_CHAT_ID` to the service’s `environment` section. Recreate the service with `docker compose up -d --no-build --pull always icloud-albums`. The service needs outbound HTTPS access to `api.telegram.org`.

Both values enable notifications at startup. Clear either value and recreate the container to disable them. Delivery errors appear in the container logs, and the sync result stays in **Logs**.

## MCP

Connect your MCP client over Streamable HTTP at your dashboard URL followed by `/mcp`. The tools are `list_albums`, `get_sync_status`, `get_run_history`, and `preview_sync`. For a planned rename, `preview_sync` returns `AlbumRename` with the `From` and `To` names.

- For token access, set `MCP_TOKEN` to a separate random token and configure the client to send `Authorization: Bearer <MCP_TOKEN>`.
- For a LAN-only deployment, leave `MCP_TOKEN` unset and set `MCP_ALLOW_UNAUTHENTICATED=true`. The app accepts private IP and loopback peers. When using a reverse proxy, restrict `/mcp` to your private network at the proxy because the app sees the proxy's address. A configured token always takes precedence.

Recreate the container with `docker compose up -d` after changing these variables.

## Run from the command line

```sh
make build
export DATA_DIR="$PWD/data"
bin/icloudAlbums2Immich --config config.yml sync --dry-run
bin/icloudAlbums2Immich --config config.yml sync --album family
bin/icloudAlbums2Immich --config config.yml serve
```

Export `IMMICH_API_KEY` before running the binary directly. Docker Compose loads the value from `.env` and forwards it to the container. A dry run reports planned album renames and leaves Immich and sync state untouched.

## Verification and release

`make check` runs local fixtures for sync and Telegram delivery without iCloud or Telegram credentials. GitHub CI also runs both scratch images. The live workflow checks Apple inventory and imports samples against a disposable Immich v3.4.2 using the API key permissions documented above. It checks repeat sync, rename in place, media playback, and mirror detachment.

Set both unlisted test links as environment secrets in GitHub’s `live-acceptance` environment. Use `ICLOUD_CLASSIC_ALBUM_URL` for a classic link and `ICLOUD_CLOUDKIT_ALBUM_URL` for an upgraded link. Include a standalone movie in both albums, a still photo in the Classic album, and a Live Photo whose still and motion are available from the CloudKit album. Run **Live Apple album checks** manually from the Actions tab to test a branch.

The controlled Classic album exposed a photo and a standalone movie. The controlled CloudKit album exposed a standalone movie and a Live Photo with separate still and motion resources. The tagged image build requires both album formats and decoded Live Photo frames in the Immich web viewer. See the [release checklist](specs/003-configuration-and-release.md).
