# A restore checks first whether the server can take it

**New**

- Before a restore, Boatyard compares what the backup takes with the disk and
  memory that are free. Too little, and it stops before anything is downloaded
  or changed, and says how much it needs. This covers databases, SQLite files,
  volumes, buckets, new databases and the data of previews.
- While a database loads, Boatyard watches the disk and ends the restore before
  it is full. What was there stays as it is.
- A restore drill checks the same before each file. What doesn't fit is skipped,
  with the reason, and an alert says that some backups were not tried.

**Changed**

- Backups note how much they take once restored.
- A restore into a new database that fails removes that database again.
- A restore waits up to 2 minutes for memory, and a drill up to 10.

**To do by hand:** nothing.

**Decisions**

- A restore leaves at least 256 MB of the disk free, a drill 1 GB.
- The size of older backups isn't known. A restore then goes by their packed
  size, which is a lower bound, and a drill by five times that.
- A drill that left something out still counts as passed when the rest did.
- With the copy of the old data turned off, a restore that has no room beside
  the database still goes over it, and can leave it incomplete if the disk runs
  short.

**Not tested**

- A disk that really fills up: the tests only pretend that it does.
- On connected servers the memory isn't checked, only the disk.
