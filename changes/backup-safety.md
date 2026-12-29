# Backups that can't be missed, restores that can't go wrong

**New**

- **Undo a restore.** What a restore replaces is saved first and listed for a
  week on the Backups page as **before a restore**. **Undo restore…** brings it
  back.
- **A broken backup no longer costs you the database.** A dump is loaded next to
  the database and checked. Postgres then swaps the two in a moment; MySQL,
  MariaDB and MongoDB are filled only after the trial worked, and get their old
  data back if that fails. So does a volume, a SQLite file or a bucket.
- **Everything, also what is added later**, on a service's Backups tab: a new
  database or volume is in the next backup by itself.
- **What isn't backed up shows up.** Databases an older job leaves out and paused
  jobs are listed under **Needs attention**; the Backups page shows them for
  volumes too. **No backups needed** ends the reminder.
- **A missed backup is made up for.** When the server was off at its hour, it
  runs about ten minutes after Passify is back, not a day later.
- **An alert when a daily backup hasn't worked for 26 hours**, whatever the
  reason, repeated once a day, and one when it works again. It goes the same way
  as other alerts, also through Passify Bridge. If the whole server is gone,
  Bridge says that it went quiet.
- **Backups over 5 GB reach S3 storage.** They are sent in parts, and a part that
  fails is sent again on its own.

**Changed**

- **Expired backups are deleted for good** in buckets that keep versions, such as
  Backblaze B2. Until now they were only hidden there, and still cost money.
  Once a day Passify also removes what it hid before, but only files older than
  every keep rule of that place and hidden for over a week.
- Assistants set up new jobs with everything included.
- Restoring over a Postgres database disconnects its clients for a moment, once,
  instead of while the backup loads. A restore needs room for a second copy.

**To do by hand:** jobs you have stay as they are. Tick **Everything** in those
that should cover new databases. If your storage key can't list or delete
versions, the place says that expired backups still take room: allow it both
(`s3:ListBucketVersions`, `s3:DeleteObjectVersion`; on B2, a key that may list and
delete files).

**Decisions**

- The copy a restore makes stays on the server only and isn't sent anywhere.
  **Keep a copy of what is there now** can be unticked when there is no room.
- An hour missed before a schedule was set or changed isn't made up for.
- A backup that fails still sends its own alert; the 26-hour one is for those that
  don't even start, and joins after 50 hours of failures.

**Not tested**

- A real Backblaze B2 bucket and a file over 5 GB: parts and versions ran against
  a stand-in and a small part size.
