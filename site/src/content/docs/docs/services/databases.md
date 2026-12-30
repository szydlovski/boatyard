---
title: Databases
description: Postgres, MySQL, MariaDB, MongoDB and Redis as first-class services.
---

A database is a service of kind `database` with an engine and a version (the image tag):

```json
{ "kind": "database", "database": { "engine": "postgres", "version": "17-alpine" } }
```

| Engine | `engine` | Example versions | Admin user |
|---|---|---|---|
| PostgreSQL | `postgres` (default) | `16`, `17`, `18`, `17-alpine` | `postgres` |
| MySQL | `mysql` | `8.4` | `root` |
| MariaDB | `mariadb` | `11` | `root` |
| MongoDB | `mongo` | `8` | `root` |
| Redis | `redis` | `7-alpine` | `default` |

Boatyard generates the password when you create it, gives the data a named volume, and adds a health check. The first database is named after the service unless you set `database`.

## Shared or dedicated

A Postgres database can be **shared**: instead of a server of its own, it gets a database and a login on the one Postgres server Boatyard runs for the whole instance. That login reaches only its own database.

```json
{ "kind": "database", "database": { "engine": "postgres", "shared": true } }
```

Shared databases are light: ten small apps don't need ten Postgres servers. The trade-offs:

- They share the server's CPU, memory and disk, so a busy one slows the others. `connections` caps how many connections each login may open (default 20, at most 100 of the server's 400).
- One version for all of them, and restarts or upgrades of the server touch them all.
- Every login can see the names of the other databases and logins on the server (Postgres shows those to everyone; hiding them breaks `pg_dump`), never their data. Use a dedicated database when even the names are private.
- No extra databases, ports, limits, volumes or other servers: those belong to a dedicated database.
- Shared or dedicated is fixed once created. To move, create the other kind and restore a backup into it.

Boatyard names a shared database and its login (the service name plus a short id, so names never clash) and generates the password. Apps reach it at `shared-postgres.internal:5432`; `${{db.url}}` gives the whole URL, as for any database. Backups dump it with `pg_dump`, without owners, so a dump restores into a shared or a dedicated database alike. Stopping a shared database closes its login and ends its connections; deleting it keeps the data (login closed) unless you choose to delete the data too.

A new shared server runs Postgres 18. One made by Boatyard 2.8 or older stays on Postgres 17 until you upgrade it: **Settings → Servers** shows the version and **Upgrade to 18…**. Boatyard then copies every shared database into a new volume, compares both, and switches over. All shared databases are away meanwhile, and the apps that use them report errors until it is over. Expect up to a minute for a little data and minutes for more: 9 databases with 300 MB took two and a half minutes on a small server with a slow disk. From 2.10 on, Boatyard shows an estimate before it starts. If anything fails, the old version starts again. The old data stays for 7 days, and you can go back to it in the same place; what was written to any shared database since is then missing. Over the API it is `POST /api/v1/system/shared-postgres/upgrade`.

An update of Boatyard sometimes needs a new container for the shared server. Boatyard then replaces it once, in the hour set for [automatic updates](/docs/updates/) (also when those are off), while nothing else runs. All shared databases are away for a few seconds; data, passwords and addresses stay. If the new container doesn't start, the old one runs again. **Settings → Servers & updates** says when a restart is due.

The panel offers both when you create a Postgres database; shared is preselected there. Through the API, the MCP server or a stack file, a spec without `"shared": true` makes a dedicated one; the MCP tools describe both side by side and favour neither. **Settings → Server** shows the shared server and which services use it (also `GET /api/v1/system/shared-postgres`, or the `system.shared_postgres` operation over MCP).

## Connecting

Other services in the same environment reach the database by its service name. Use a reference rather than copying the password:

```
DATABASE_URL = ${{db.url}}
```

`${{db.url}}` is the admin connection URL (`postgres://`, `mysql://`, `mongodb://` or `redis://`). Also available: `.host`, `.port`, `.user`, `.password`, `.name`, and the upper-case aliases `.DATABASE_URL`, `.REDIS_URL`, `.MYSQL_URL`, `.MONGO_URL`. See [Variables](/docs/variables/#references).

## More databases on one server

```json
"database": {
  "engine": "postgres", "version": "17",
  "databases": [{ "name": "crm" }, { "name": "analytics", "user": "metabase" }]
}
```

Each extra database gets its own owner and generated password. Boatyard creates missing ones on every deploy and keeps the passwords in step. Reference them as `${{db.crm.url}}`.

## Reaching it from your machine

Databases aren't published to the internet. Open an SSH tunnel, or publish a [TCP port](/docs/services/tcp-ports/) if you really need one. `boatyard run` and `boatyard env pull` give you the variables with references resolved.

## Backups

Pick the database on the service's **Backups** tab and it is dumped on schedule with `pg_dump`, `mysqldump` or `mongodump` (Redis as its volume). See [Backups](/docs/backups/).

## Upgrades

An image that behaves like the official one can take its place, with its tag: `"image": "timescale/timescaledb:2.17.2-pg17"` or `"image": "pgvector/pgvector:pg17"`. Set `version` to the engine's version too.

Changing `version` to another minor version redeploys with the new image on the same volume. A new major version of Postgres, MySQL or MariaDB can't read the old files, so it can't be set there: use [Upgrade](/docs/services/database-upgrades/), which copies the data over and keeps the old one for 7 days.
