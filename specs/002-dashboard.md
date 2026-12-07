# Dashboard

- Serve an embedded dashboard over HTTP. Per-album status includes photos, standalone videos, Live Photos, last and next run, recent results, and errors.
- Serve the dashboard favicon from the same origin as an embedded PNG.
- Preview reads the current source and destination and displays planned changes. It does not upload, create albums, change memberships, persist results, or advance the removal counter.
- Sync Now and scheduled runs use one worker. At most one run executes at once. A busy interactive request receives a status explaining that the worker is busy. Scheduled runs recur hourly by default. A zero interval disables them.
- Dashboard actions require same-origin POSTs. The reverse proxy provides authentication, HTTPS, and access control. Configure the public origin when the proxy changes the request host or scheme.
- The Configuration tab displays effective settings and their source. Environment overrides and startup settings are read-only. The tab supports adding, editing, and removing albums and changing the schedule. Saving configuration applies to subsequent runs. A running sync keeps its initial configuration.
- Expose the same configuration operations through the authenticated JSON API under `/api/config` and `/api/albums`. Require an `If-Match` revision for writes, validate the entire resulting file, and replace it atomically. Omit credentials and album share links from read responses. Blank link fields in edits keep the existing link.
- Optionally serve a read-only MCP endpoint at `/mcp` over Streamable HTTP. It lists albums, shows status and recent runs, and previews syncs through the existing worker. Require a separate MCP bearer token and validate browser origins. Omit share links and credentials from results.

## Acceptance

- Test read-only status, Preview, Sync Now, wrong-origin and wrong-method rejection, exclusion between manual and automatic work, and disabled and active schedules.
- Verify that the dashboard advertises its favicon and that the icon request returns a valid PNG.
- Verify configuration CRUD in the dashboard and the API, stale revision rejection, authentication boundaries, and configuration changes picked up by subsequent runs.
- Verify MCP tool discovery, authentication, status, history, and preview through a standard client.
