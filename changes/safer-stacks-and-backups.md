# Stacks that keep to themselves, and backups that miss less

**New**
- A stack deploy that fails, or that you cancel, puts the previous version back. Before, the whole stack could stay down, its database included.
- Backups list the databases that an app made itself on a Passify database, and `postgres` when it holds tables. Jobs with **Everything** save them from the next run on; other jobs show what they leave out under **Needs attention**.
- Folders that a compose stack writes to beside its file, such as `./data`, can be backed up and restored like volumes.

**Fixed: stacks**
- Two compose stacks in one environment with a service of the same name, such as `db`, could get each other's connections. Each now reaches its own. An app or database of Passify keeps its name next to such a stack.
- Deleting a service that was to take over a running stack, but was never deployed, no longer takes that stack down.

**Fixed: backups and restores**
- A volume's backup was also written into Docker's log, about four times its size, which could fill the disk.
- MongoDB documents that a validator refuses today are restored too, and a restore that loses documents fails instead of reporting success.
- A volume is only emptied once its backup has been read to the end and there is room for it.
- Restoring MySQL no longer fills the disk through its binary log. MySQL, MariaDB and MongoDB aren't emptied when there is no room to try the backup first.
- Postgres: when what a restore replaced can't be saved, the restore says so and fails, and a later one doesn't delete that data.
- MySQL and MariaDB in a stack without root's password: a backup that the login can't load is refused before the database is emptied.
- A new MySQL or MariaDB service called `mysql` gets the database `app`. `mysql` is the server's own, and its backups couldn't be restored.
- Passify Bridge: a restart right after connecting could make Passify stop over and over.

**To do by hand:** redeploy stacks that share a service name with another stack or service in their environment. They keep to themselves from then on.

**Decisions**
- From outside the stacks, a plain name that two of them have still leads to either one. Use `<stack>-<service>`.
- Restores of MySQL aren't written to its binary log. A replica of your own doesn't get them.
- Existing MySQL services whose database is `mysql` stay as they are. Backups made from now on hold only your tables and can be restored into a new database.

**Not tested**
- Volumes on a file system that compresses (ZFS, Btrfs): the check for room counts unpacked sizes, so it may refuse a restore that would fit.
