# Passify Bridge

- An instance can report to Passify Bridge, a separate app that watches several
  instances (Settings → Passify Bridge, `passify bridge`). It joins with a code,
  after showing what will be sent.
- Every 30 seconds, and within 5 seconds of a change: servers, services, what
  needs attention, backups, sites, alerts. Never variables, settings, logs or
  secrets. The list of fields is fixed (`internal/report/report.go`), and a test
  fails when it changes.
- "Send notifications through Bridge", off by default and only there while
  connected. An alert Bridge hasn't taken within 2 minutes goes out through the
  instance's own channels. When Bridge is gone for 10 minutes, the instance says so.
- After an outage, the last 24 hours of server figures and alerts follow.
- Not offered to agents over MCP: it sends data elsewhere.
- "What needs attention" is worked out on the server now (`GET /attention`), so
  the panel, the MCP overview and Bridge show the same list.

Bridge itself (`cmd/passify-bridge`, `internal/bridge`, `web/src/bridge`):

- A separate app with releases of its own, tagged `bridge-v…`, which are never
  GitHub's "latest". Its notes are in `cmd/passify-bridge/CHANGELOG.md`, so this
  part doesn't go into Passify's.
- `scripts/install-bridge.sh` for systemd and OpenRC. Guide: `site/…/bridge.md`.
- **Decisions:** while Bridge has nowhere to send alerts it doesn't take them,
  and the instance sends them itself.
- **Updates itself** from its settings, only when someone presses the button. It
  needs no root: the new version lives in the data folder and the installed one
  starts it (`internal/bridge/self`). A version that doesn't answer is taken back
  together with the database. Root never starts a file another user could write.
- **Light:** about 20 MB of memory. An instance's state is written to the disk
  every 5 minutes instead of every report; alerts and history still at once.
- **Tested** by `make e2e-bridge`: two real Passify servers in containers, a cut
  network, Bridge down, and installing on clean systems.
- **Not tested:** push notifications on a real phone, a real sign-in provider,
  and weeks of use.
