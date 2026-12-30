# Shared Postgres

**New**

- Upgrade the shared Postgres server from 17 to 18, with everything on it:
  **Upgrade to 18…** under Settings → Servers, or
  `system.shared_postgres.upgrade` over MCP. Boatyard copies all shared
  databases, compares both copies (every table's row count), and switches. All
  shared databases are away meanwhile: about 10 seconds for a little data,
  longer for a lot.
- If anything fails, or Boatyard is stopped halfway, a working server is left:
  the old one, or the new one once it runs.
- The old data stays for 7 days. Go back to it or delete it in the same place.
  Going back loses what was written to any shared database since.

**Changed**

- A new shared Postgres server runs Postgres 18. One that is there already
  stays on 17 until you upgrade it, also when its container has to be made anew.
- A new shared Postgres server sorts text the way people do (ICU's root locale).
  Before, letters such as Ł, É and Ö came after z. Databases that are there
  already keep their order, also after an upgrade; a query can ask for the new
  one with `COLLATE "und-x-icu"`.
- When a newer Postgres image sorts some letters differently, Boatyard builds
  the shared databases' indexes again, so that every row is still found.
- Shared databases show the version their server really runs, and restore
  drills use it.
- A script that runs out of memory during garbage collection says so, instead of
  "stopped unexpectedly".

**Fixed**

- Restoring a backup in place of a Postgres database that sorts with ICU failed
  with a syntax error, and nothing was changed. It works now.

**Not tested**

- Going back to an older Boatyard after the upgrade. By the code it keeps
  working while the server's container exists. If the container is lost there,
  the older version doesn't know the new data volume: don't go back that far.
- An upgrade with many gigabytes of data.
