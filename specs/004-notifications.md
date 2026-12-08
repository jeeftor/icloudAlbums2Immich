# Telegram notifications

- Read `TELEGRAM_BOT_TOKEN` and `TELEGRAM_CHAT_ID` at startup. Both are optional and both must be present to enable delivery. The destination can be a private chat, a group ID, or a channel username. Keep the values out of YAML, dashboard and API responses, and logs.
- For CLI and dashboard syncs, send one outbound Telegram message after saving each qualifying result. Alert for a failure, for an Apple throttle with its next eligible retry time, and for a successful run that adds, uploads, or detaches items or recovers from a previous failure. Stay quiet for previews, user stops, requests skipped during the same cooldown, and ordinary no-change runs.
- Include the album name and saved operation counts, a short failure reason, and an album-card URL when the dashboard origin is configured. Report processing progress for throttled runs with a measured inventory. Redact URLs and credentials from free-text messages. Disable Telegram link previews.
- Call Telegram's `sendMessage` API with a short timeout and one delivery attempt. Log delivery failures with safe diagnostics and preserve the saved sync result. Delivery requires outbound HTTPS from the service and uses the configured chat.

## Acceptance

- Simulate Telegram responses to verify message content, opt-in behavior, one alert per cooldown, recovery notification without changes, and quiet previews and no-change syncs.
- Verify that a failed Telegram request leaves the saved run and CLI result intact and omits the bot token from logs. Verify that the documented Docker configuration forwards both environment variables.
