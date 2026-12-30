# Shared Postgres

**Changed**

- A new shared Postgres server runs Postgres 18. One that is there already
  stays on 17, also when its container has to be made anew: a new major version
  can't read its data.
- Shared databases show the version their server really runs, and restore
  drills use it.

**Not tested**

- Going back to an older Boatyard with a shared server on 18. By the code it
  keeps working while its container exists, but is shown as 17.
