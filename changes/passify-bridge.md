# Passify Bridge: the instance's side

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
