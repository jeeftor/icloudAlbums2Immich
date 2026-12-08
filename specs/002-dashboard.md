# Dashboard

- Serve an embedded dashboard over HTTP. Per-album status includes photos, standalone videos, Live Photos, last and next run, recent results, and errors.
- Show the latest available iCloud inventory counts separately from the last sync outcome. Label counts with the completion time of the preview or sync that read them. A failed or stopped read without counts does not represent an empty album. A verified empty inventory shows zero counts.
- Serve the dashboard favicon from the same origin as an embedded PNG.
- Use a shared, responsive theme for Dashboard and Configuration, with light and dark modes, visible keyboard focus, and clear per-album status. Keep Add album above the configured album list, with expandable editing for existing albums.
- Apply the same light and dark palette to Dashboard, Configuration, and Logs. Group inventory and action controls on each album card, and display run history as a readable timeline with text labels for outcomes.
- Show the running build version in the footer of both pages. Match the value reported by the CLI.
- Preview reads the current source and destination and displays planned media changes and the current and proposed names for an existing album that would be renamed. It does not upload, create or rename albums, change memberships, persist results, or advance the removal counter.
- Label this action Preview sync and show an immediate pending state while the browser waits for the result. Disable duplicate run actions during a preview and bring the result into view when it finishes. Plain form submission remains available with scripts disabled.
- Show the next eligible retry time on the album card after Apple throttles it. A failed preview explains the error and marks planned changes unavailable. Show inventory counts when the source read succeeded. A Classic preview compares inventory and saved state without verifying temporary download links.
- Display live activity for dashboard previews and background syncs. A single-album run appears inside its album card. An all-album run shows the current album above the list. Show the actual stage and elapsed time, with resolved Classic media links and processed sync items where totals are available. Preview preserves media state and run history. Apple throttling can save an operational cooldown.
- Show a progress bar and percentage for live stages that track completed items. Keep the item count and elapsed time. Show the stage label and activity indicator when no measured progress is available.
- Offer Stop sync for the active background run, including a scheduled run. A same-origin POST identifies the exact run it is stopping. Keep the worker occupied until cancellation and cleanup finish. Leave work already applied in place so the next run can resume.
- Provide a Logs tab with recent persisted sync results across all albums, including stopped runs. Show timestamps, durations, counts, warnings, and errors. Preview results are never recorded.
- Sync Now and scheduled runs use one worker. At most one run executes at once. A busy interactive request receives a status explaining that the worker is busy. Scheduled runs recur hourly by default. A zero interval disables them.
- Dashboard actions require same-origin POSTs. The reverse proxy provides authentication, HTTPS, and access control. Configure the public origin when the proxy changes the request host or scheme.
- The Configuration tab displays effective settings and their source. Environment overrides and startup settings are read-only. The tab supports adding, editing, and removing albums and changing the schedule and album-name prefix. Saving configuration applies to subsequent runs. A running sync keeps its initial configuration.
- Label the setting source and editability separately, using text and color. Explain that you can edit file-owned startup settings in YAML and apply them by restarting the container.
- Dashboard and Configuration link to the original iCloud gallery. Configuration can reveal the full saved link for copying, including environment-managed albums. The reverse proxy protects the browser pages. Never send the dashboard URL as a referrer to the gallery.
- Both pages identify the iCloud link format as Classic or CloudKit. Show the planned Immich album name on the dashboard using the effective configuration, including the prefix.
- With a browser-facing Immich URL configured, link to the managed destination album from the dashboard once its Immich ID is known.
- Give each album card a stable fragment based on its configured ID. An Immich album backlink opens that card on the dashboard.
- Expose the same configuration operations through the authenticated JSON API under `/api/config` and `/api/albums`. Require an `If-Match` revision for writes, validate the entire resulting file, and replace it atomically. Omit credentials and album share links from read responses. Blank link fields in edits keep the existing link.
- Optionally serve a read-only MCP endpoint at `/mcp` over Streamable HTTP. It lists albums, shows status and recent runs, and previews syncs through the existing worker. Validate browser origins and omit share links and credentials from results.
- A configured `MCP_TOKEN` always requires bearer authentication. With no token, `MCP_ALLOW_UNAUTHENTICATED=true` enables access from direct private or loopback peers. The endpoint is disabled when neither setting enables it. Use unauthenticated mode only on private networks. If you use a proxy, restrict access to `/mcp` at the proxy because the app sees the proxy's address.

## Acceptance

- Test read-only status, Preview, Sync Now, wrong-origin and wrong-method rejection, exclusion between manual and automatic work, and disabled and active schedules.
- Verify that the dashboard advertises its favicon and that the icon request returns a valid PNG.
- Verify configuration CRUD in the dashboard and the API, stale revision rejection, authentication boundaries, and configuration changes picked up by subsequent runs.
- Verify the gallery and saved-link controls for both supported iCloud link formats. Check that REST and MCP responses omit them. Verify both browser pages at desktop and phone widths.
- Verify Dashboard, Configuration, and Logs on phone and desktop in light and dark mode. Verify that labels, progress, setup forms, collapsible sections, and actions remain readable and accessible.
- Verify the build version on both pages matches the CLI, and verify the source and editability labels for environment, file, and default settings.
- Verify that the dashboard destination name reflects the default, edited, and cleared prefix, and that both link formats are labeled on both pages.
- Verify that the Immich link uses the browser-facing base URL and the saved destination ID. Verify that a missing base URL or destination ID hides the link.
- Verify in a browser that a slow preview shows progress immediately, prevents duplicate requests, and displays the result or a recoverable error.
- Verify that a stored failure from an older release cannot display zero inventory counts as though verified. A new preview shows its counts while the card and Logs retain the last sync outcome.
- Verify that activity changes as the worker reads iCloud, checks Immich, and reconciles media. Verify single-album placement, batch placement, and updated item counts.
- Verify that tracked stages show the same percentage on initial render and after polling, and that stages without measured progress hide the bar.
- Verify Stop sync rejects wrong origins and stale run IDs, waits for a clean stop, records the outcome in Logs, and allows a subsequent sync to reuse completed work.
- Verify MCP tool discovery, authentication, status, history, and preview through a standard client.
- Verify the dashboard and MCP preview show the current and proposed names for a planned album rename. Omit the rename when the name already matches.
- Verify unauthenticated MCP discovery on a private peer, rejection of public peers and foreign browser origins, and bearer-token precedence when both settings are present.
