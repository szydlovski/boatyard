---
title: Backups and restore
description: Encrypted backups of Boatyard itself and of your databases and volumes, on the server, in S3, on a NAS or on another server.
---

Boatyard has two backup systems that work the same way. Both encrypt each file with the key in `data/backup.key`, read it back to check it, and keep it on the server, in one or more storage locations, or both.

:::caution[Copy the backup key off the server]
**Backups → Show key.** Without it the backups can't be read. The key is never inside the backups themselves.
:::

## Storage locations

Add places for copies once in **Settings → Backups → Storage locations**:

| Kind | For | You need |
|---|---|---|
| **S3 bucket** | Cloudflare R2, Backblaze B2, AWS S3 and the like | Endpoint, bucket and a key |
| **SFTP** | A NAS or another server | SFTP turned on, a user, a password or private key |
| **Mounted folder** | A share (SMB, NFS) you mounted on the server | The path, such as `/mnt/nas/boatyard` |

**Check and save** writes a small file, lists it, reads it back and deletes it.
Give every Boatyard its own folder or prefix. Two locations can't be the same
place.

**SFTP** shows the server's fingerprint first. Compare it with what your NAS
shows, then confirm. From then on any other server is refused, so nobody can
pose as it. After reinstalling the NAS, confirm the new one.

**Mounted folder:** Boatyard leaves a file named `.boatyard-backups` there. When
the file is missing, or the folder is on the server's own disk, the share is
not mounted: Boatyard writes nothing instead of filling the server's disk.
Mount the share so that the user running Boatyard (root) may write to it, and
mount it at boot.

New to it? [Try your NAS](/docs/try-your-nas/) takes ten minutes.

## Choosing where backups go

- **Boatyard's own backup** and **app backups** each have a list of places, under
  **Settings → Backups**. Restores read the first one first.
- A service can have places of its own: on its **Backups** tab, untick
  **Copy to the usual places**.
- **Keep** says how long copies stay in a place: every backup of the last days,
  then the last one of each week, then of each month. The three newest and the
  newest good one always stay.
- When a service goes back from its own places to the usual ones, or isn't
  backed up any more, the copies it already has keep the rule they were made
  under. The three newest stay until you delete them there yourself.

Backups over 128 MB go to S3 storage in parts, so their size isn't limited by
the 5 GB of a single upload.

In buckets that keep old versions, such as Backblaze B2, expired backups are
deleted with all their versions. The key must be allowed to list and delete
versions (`s3:ListBucketVersions`, `s3:DeleteObjectVersion`); if it isn't, the
place says under **Storage locations** that expired backups still take room.

## When a place is down

The backup is made and checked on this server first, then sent to every place at
the same time. One that is off, full or stuck doesn't hold up the others or the
next backup. The run says **Copy missing**, you get one alert (repeated once a
day while it lasts), and Boatyard tries again after 5 minutes, 15 minutes and
then every hour. **Try now** does it at once. When the place is back, the
missing copies are sent from the files on this server, and you get a second
message.

Files that a place still misses wait on this server for up to 14 days, also with
**Keep copies on this server** off. With less than 10 GB free only the usual
number stays, so a dead NAS can't fill the disk; older ones then never reach it.

## Boatyard itself (automatic)

Every night (03:00 server time by default) Boatyard takes a consistent copy of its data directory: `boatyard.db` through SQLite's `VACUUM INTO`, the master key, the API token and the rest. The last 3 runs stay in `data/backups/system/`; pick a storage location so they survive losing the server. No app data is in it, apart from what Compose stacks wrote to folders beside their file, without its owners: back those up with the stack.

## Your apps (opt in)

Nothing of yours is backed up until you choose. On a service's **Backups** section tick **Everything, also what is added later**, so a new database or volume is in the next backup by itself. Untick single ones to leave them out. Or pick only:

- **Databases**: dumped with `pg_dump`, `mysqldump` or `mongodump`. Databases that an app made on the server itself are listed too, and so is Postgres's `postgres` once it holds tables. Redis is backed up as its volume.
- **Named volumes**: a tar of the volume. Leave large ones you don't need out.
- **Folders of a stack**: a folder that a Compose stack writes to beside its file, such as `./data`, is handled like a volume. Folders elsewhere on the server, which need **Allow host access**, aren't backed up.
- **Bucket files**: read while the [bucket](/docs/services/buckets/#backups) runs.
- **SQLite databases**: Boatyard finds them in the service's volumes and copies just that file, through SQLite's own backup, while the app keeps running. Pick this instead of the volume to leave the other files out, or next to it: a plain copy of a SQLite file the app is writing to may be damaged.

and the hour to run. The project's **Settings** shows every service's backups in one place, and the **Backups** page shows everything. App backups go to `data/backups/apps/`, storage locations, or both, with their own retention.

Databases that a job neither covers nor leaves out on purpose, and paused jobs, are listed under **Needs attention**. For a service that can do without, choose **No backups needed**.

Databases inside Compose stacks can be [adopted](/docs/services/compose/#databases-inside-a-stack) so they're dumped instead of copied as files.

## When a backup is missed

If Boatyard was off or busy at the hour, the backup is made as soon as it can be,
about ten minutes after Boatyard is back. A run that breaks off as a whole is
tried up to three times.

A daily backup that hasn't worked for 26 hours raises an alert, whatever the
reason, then once a day until it works. The alert goes wherever
[alerts](/docs/alerts/) go. A server that is gone can't send one: for that, let
[Boatyard Bridge](/docs/bridge/) watch it, which tells you when it goes quiet.

## Restoring

**Restore…** on a run uses the first good copy: this server's, then the places
in order. Pick another under **From**. A copy is downloaded and checked before
anything is overwritten.

A backup and a restore of the same service wait for each other. The other
services' backups go on meanwhile.

**What a restore replaces is saved first.** It is listed for a week as **before a
restore**, on this server only, and **Undo restore…** brings it back. Without
room for it, untick **Keep a copy of what is there now**.

A database can be replaced while it runs, though it's better to stop the apps that
write to it. The backup is loaded next to it and checked; if it doesn't load,
nothing changes. Postgres then swaps the two and disconnects clients for a
moment. MySQL, MariaDB and MongoDB are emptied and filled, and get their old data
back if that fails. Both need room for a second copy of the database, and nothing
is touched without it.

**A restore first looks whether the server can take it:** is there disk and
memory for this backup? A big one is refused before anything is downloaded or
changed, and the message says how much it needs and how much is free. While a
database loads, Boatyard watches the disk and ends the restore before it is full.
A restore into a new database that fails removes that database again. A restore
stays out of MySQL's binary log, so a replica or
another program that reads that log doesn't see it.

When Postgres was swapped but the old data couldn't be saved, the restore fails
and says so. The old data then stays on the database server as
`<name>__boatyard_old`, and the next restore that keeps a copy saves it first.

A MySQL or MariaDB inside a stack is restored with the login in the stack's
environment. Without root's password, a backup with views or triggers that root
made is refused before anything changes: add the password, or restore into a
database service of its own.

To look at a backup without touching anything, restore it into a new database. Stop a service before restoring its volume or a SQLite database. A volume's backup is read to its end, and its size compared with the free space, before the volume is emptied; restoring a SQLite database leaves the volume's other files alone.

Moving Boatyard to a new server:

```sh
# install Boatyard on the new server, then:
sudo systemctl stop boatyard
sudo /opt/boatyard/boatyard-server backup restore-data -key key.txt -force data.tar.gz.pfyb /opt/boatyard/data
sudo systemctl start boatyard
# deploy the services, then restore their databases and volumes from the Backups page
```

Decrypting any single file, for `pg_restore` or `tar` (a SQLite database is gzipped: `gunzip` it):

```sh
boatyard-server backup decrypt -key key.txt pg-acme.production.db-db.dump.pfyb db.dump
```

## Command line and assistants

```sh
boatyard op storage.list
boatyard op storage.hostkey --body '{"host":"nas.example.com","port":22}'
boatyard op backups.copies.retry --body '{}'
boatyard drill run
```

Over MCP, the `backups` tool shows where each copy is and takes
`storage: ["NAS", "Cloud"]` for a service. Places are added by a person in the
panel, so no password passes through a chat. Backup settings are not part of
`boatyard.json`.

Boatyard proves its backups come back with [restore drills](/docs/restore-drills/).
