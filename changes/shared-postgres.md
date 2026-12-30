# Shared Postgres

**Changed**

- A new shared Postgres server runs Postgres 18. One that is there already
  stays on 17, also when its container has to be made anew: a new major version
  can't read its data.
- A new shared Postgres server sorts text the way people do (ICU's root locale).
  Before, letters such as Ł, É and Ö came after z. A server that is there
  already keeps its order; a query can ask for the new one with
  `COLLATE "und-x-icu"`.
- Shared databases show the version their server really runs, and restore
  drills use it.

**Fixed**

- Restoring a backup in place of a Postgres database that sorts with ICU failed
  with a syntax error, and nothing was changed. It works now.

**Not tested**

- Going back to an older Boatyard with a shared server on 18. By the code it
  keeps working while its container exists, but is shown as 17.
