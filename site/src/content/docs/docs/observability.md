---
title: Metrics, traffic and logs
description: Server and service metrics, privacy-friendly traffic analytics, and optional log history.
---

## Metrics

Boatyard samples every server every 15 seconds: CPU, load, memory, disk use of the data and Docker directories, disk and network throughput, and CPU and memory per service. Samples are kept a day, then as 5-minute averages for 30 days, in Boatyard's own database (so they're in its backup).

Each server's page charts them over 1 hour to 30 days and lists the services using the most. Each service's **Overview** and **Observe** tabs chart its own.

```
GET /api/v1/servers/local/metrics?range=24h
```

Host numbers come from `/proc`, so metrics are collected on Linux.

## Disk space

Each server's page shows what fills its disk: volumes, images, build cache, containers with their logs, Boatyard's own files (backups, published sites, uploads) and everything else. Open a line for its biggest items and which service each belongs to. `boatyard disk [server]` prints the same, and over MCP it's the `servers.disk` operation.

Once a day, and when you press **Clean up…** there or run `boatyard disk clean`, Boatyard removes on every server:

- images it built or downloaded that no container has. The one each service runs and the two before it stay for rollbacks, and so does what Boatyard asked for in the last 24 hours.
- the build cache of the images it removes, build cache that no build used for a week, and the longest unused beyond a tenth of the disk (at least 2 GB, at most 20 GB). Cache of layers that images have too counts, as Docker keeps its own copy of them. The next build of an app may take longer after that.
- images without a name, and copies kept for other servers that no service needs.

It never touches volumes, or images that Boatyard didn't bring: the page lists those as unused, and `docker image rm` removes them. A downloaded image only goes while its registry still has exactly that one, so an image you built or loaded on the server by hand stays.

The disk figures leave out what the file system reserves for root, as `df` does for its percentage.

## Traffic analytics

Every request the proxy serves is counted per service from Caddy's access log:

- Requests by status class and server-error rate
- Bandwidth
- Latency p50, p95 and p99
- Unique visitors
- Top paths (ids grouped as `:id`) and referring sites

The service's and the project's **Observe** tabs chart it over 1 hour to 30 days, and `boatyard traffic acme.production.web` prints it.

**Nothing leaves the server and no addresses are stored.** Visitors are a HyperLogLog sketch per day over a hash salted with a random value that's thrown away after two days. Bots and scripts are counted but kept out of visitors. Caddy's own HTTP → HTTPS redirects aren't counted.

Minutes are kept 48 hours; hours (with paths) and days 90 days. **Settings → Network** turns it off.

## Logs

The **Logs** tab streams recent output from Docker (`json-file`, 10 MB × 3 per container; a compose file can [set another size](/docs/services/compose/#logs)).

### Log history

For history across restarts and deploys, **Settings → Integrations → Log history** deploys [Vector](https://vector.dev) and [VictoriaLogs](https://docs.victoriametrics.com/victorialogs/) with one click, as services of a `logs` project. Or deploy Vector alone and ship to your own VictoriaLogs or Loki. Vector reads the Docker logs of every Boatyard container, and each service's Logs tab gets a **History** view that searches them. Boatyard itself stores no logs.
