# Dashboard

- Serve an embedded dashboard over HTTP. Per-album status includes photos, standalone videos, Live Photos, last and next run, recent results, and errors.
- Serve the dashboard favicon from the same origin as an embedded PNG.
- Preview reads the current source and destination and displays planned changes. It does not upload, create albums, change memberships, persist results, or advance the removal counter.
- Sync Now and scheduled runs use one worker. At most one run executes at once. A busy interactive request receives a status explaining that the worker is busy. Scheduled runs recur hourly by default. A zero interval disables them.
- Dashboard actions require same-origin POSTs. The reverse proxy provides authentication, HTTPS, and access control. Configure the public origin when the proxy changes the request host or scheme.

## Acceptance

- Test read-only status, Preview, Sync Now, wrong-origin and wrong-method rejection, exclusion between manual and automatic work, and disabled and active schedules.
- Verify that the dashboard advertises its favicon and that the icon request returns a valid PNG.
