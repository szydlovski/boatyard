---
title: Restore drills
description: Every week, Boatyard restores its newest backups somewhere harmless to prove they work.
---

A backup you've never restored is a hope. **Backups → Restore drills** turns it into a fact.

Every Sunday at 05:00 (adjustable), and whenever you run one (`boatyard drill run`), Boatyard takes the newest copy of every backed-up file. When the run went offsite, it reads the copy **from S3**, because that's the one that matters once the server is gone. Then it decrypts and restores it somewhere harmless:

| Backup | How it's checked |
|---|---|
| Boatyard's data archive | Unpacked to a temporary folder; the database must pass SQLite's integrity check and every stored secret must open with the restored master key |
| SQLite databases of apps | Unpacked to a temporary file; it must pass SQLite's integrity check, and its tables and rows are counted |
| Database dumps | Loaded into a throwaway server of the same engine and version with no network; tables and rows counted |
| Volume archives | Unpacked in a throwaway container; files counted |

Everything is removed afterwards.

## Never at your apps' expense

A drill is the least urgent thing on the server. Its containers get a sliver of
the CPU and at most a quarter of the memory (never more than 4 GB). It stands
still while anything is built, restored, moved, upgraded or backed up, and also
while your apps are short of memory; then it goes on where it was.

Before each file, the drill looks whether the server can take it. A file that
needs more memory or disk than there is to spare is **skipped**, and says how much
it needs. At least 1 GB of the disk stays free, and a drill that comes close to
using that up is ended. A skipped file proves nothing about its backup, so an
alert tells you which drills left some out. **Stop** on
the Backups page, or `boatyard drill stop`, ends a drill at once. A stopped
drill counts neither as passed nor as failed, and so does one that a restart
of the server cut off.

## Copies in other places

The drill also looks into every storage location: are all copies there, with
the right size? One is downloaded in full and compared, a different one each
week. Missing and damaged copies are sent again if this server still has them.
A damaged or missing copy fails the drill, and automatic updates wait. A place
that is merely off doesn't fail it; that has its own alert.

A failed drill sends a **critical alert**, and [automatic updates](/docs/updates/) wait for a passing one.

The release workflow runs the same drills against real Postgres, MariaDB and MongoDB before it publishes anything.
