# Shared Postgres

**Changed**

- Before an upgrade of the shared Postgres server, Boatyard says about how long
  all shared databases will be away, and that the apps that use them report
  errors until then. Assistants get the same estimate and are told to pass it on.
- The notes of 2.9.0 and the docs named only the quickest case, 10 seconds. They
  now say what a small server really needs.

**Fixed**

- Upgrading the shared Postgres server, or going back to its old data, could
  fail with "in use by another operation" because the panel was just reading the
  server's size. Nothing was changed, and a second try worked. Boatyard now waits
  for that.

**Not tested**

- How close the estimate is on other disks and with many gigabytes. It goes by
  one real upgrade: 9 databases with 307 MB, two and a half minutes. A faster
  disk needs less time.
