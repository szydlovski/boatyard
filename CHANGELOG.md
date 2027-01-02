# What's new in Boatyard

One section per version, newest first. Boatyard shows these notes before and
after an update, and a release can't be published without its section. Pieces
of work that aren't released yet are in `changes/`.

## 2.13.1 (2027-01-02)

An exported file could hold a password. This version keeps it out. If you exported an apps file or a `boatyard.json` before, look through it once, as described below.

### Fixed

- **A password written next to a reference no longer goes into an exported file.** A value like `postgres://app:password@${{db.host}}` was exported as it is. Now only variables and build arguments that are one reference and nothing else go in. The others stay in Boatyard, and the export names them.
- **Assistants can export apps whose name sounds like a secret.** An app or service with "secret", "token" or "password" in its name came back hidden whole.
- **A copy made before a restore is listed as soon as the restore ends.** On a Backups page that was already open, it could take 30 seconds. The copy itself was always made.

### Changed

- **Assistants and read-only sign-ins see plain references,** such as `${{db.url}}`. Every other value stays hidden.

### To do by hand

- Look through files you exported with an older version: in `env` and `build.args`, a password may stand next to a reference. If such a file was shared, change that password. Files exported through an assistant had these values hidden.

## 2.13.0 (2027-01-02)

Describe several apps in one file, see what would change, and apply it in one go. Nothing changes on your server until you apply a file, and there is nothing to do by hand after the update.

### New

- **Several apps from one file.** `boatyard plan <file>` shows what would change, `boatyard apply <file>` asks and does it. An app is a named group of services in a project, so one project can hold several. See [Several apps from one file](https://szydlovski.github.io/boatyard/docs/apps-file/).
- **Only what the file names.** Every other service stays as it is, and you still change it by hand.
- **Start from what runs.** `boatyard apps export` writes the file, and `--adopt` hands the services over to it. Nothing restarts when their settings stay the same.
- **One file covers** apps, databases and buckets (also shared ones), domains, cron jobs, daily backups and the secrets a person fills in. Deploys from CI can keep choosing an image's tag.
- **Previews for pull requests.** A preview key can preview one file and nothing else: `boatyard tokens create-preview`.
- **Who applied what.** `boatyard apps` shows what the files manage, `boatyard apps history` every apply.

### Changed

- **The panel names the file** on a service that an apps file manages, and its settings are read-only there.
- **A `boatyard.json` can ask for key pairs** (`ed25519`, `p256`, `rsa`) among its generated inputs.
- **Rename your GitHub App** on GitHub and Boatyard follows: its name and links in Settings update by themselves.
- **The assistants' overview** no longer calls an environment locked by its file when that file was applied by hand.

### Fixed

- The first shared bucket on a server could fail to deploy when another service started at the same moment.

### Good to know

- An apply never deletes anything. A service taken out of the file keeps running, and you change it by hand again.
- Applying needs full access, so it runs from your computer. CI only previews.
- An apply that would do something else than its preview showed is refused.

## 2.12.0 (2026-12-31)

A restore now checks first whether the server can take it, and stops before it fills the disk. There is nothing to do by hand after the update.

### New

- **A check before every restore.** Boatyard compares what the backup takes with the disk and memory that are free. If there is too little, it stops before anything is downloaded or changed, and says how much it needs. This covers databases, SQLite files, volumes, buckets, new databases and the data of previews.
- **The disk is watched while a database loads.** The restore ends before the disk is full, and what was there stays as it is.
- **Restore drills check the same** before each file. What doesn't fit is skipped, with the reason, and an alert says that some backups were not tried.

### Changed

- **A restore into a new database that fails** removes that database again.
- **A restore waits for memory** for up to 2 minutes, and a drill for up to 10.
- **A restore leaves at least 256 MB of the disk free,** a drill 1 GB.
- **Backups note how much they take once restored.** For older ones that isn't known: a restore then goes by their packed size, which is a lower bound, and a drill by five times that.

### Good to know

- A drill that left some backups out still counts as passed when the others did.
- With the copy of the old data turned off, a restore that has no room beside the database still goes over it. If the disk runs short then, the database is left incomplete.
- On connected servers only the disk is checked, not the memory.

## 2.11.0 (2026-12-31)

Heavy work can no longer take the server down. Restore drills give way to everything else, builds take turns, and SSH, Docker, the proxy and Boatyard always keep some memory and CPU. There is nothing to do by hand after the update.

### Before you update

- **The first build of each app** after the update builds everything once more, so it takes longer once.
- **A build that only just fitted into memory** may now fail, with a message that says so. A memory limit on your largest app makes room.

### New

- **Heavy work takes turns.** Builds, restores, moves, database upgrades and backups run one at a time, or two at a time on servers from 8 CPUs and 15 GB. A deploy that waits says so in its log. Before, any number of them ran at once.
- **Builds have limits.** They get the memory your apps leave free, less a small reserve, and never more than 60% of the server's. They get only the CPU time that nothing else wants. Before, Linux ended whatever it liked when memory ran out, such as the proxy or a database.
- **SSH, Docker, the proxy and Boatyard keep some memory and CPU,** so that you can sign in and use the panel however busy the server is. The same goes for connected servers.
- **Stop a restore drill at once:** on the Backups page, with `boatyard drill stop`, or with `backups.drills.stop` over MCP.
- **Two settings** in `/etc/boatyard/boatyard.env` change the limits: `BOATYARD_HEAVY_JOBS` and `BOATYARD_BUILD_MEMORY_MB`.

### Changed

- **A restore drill gets a sliver of the CPU** and at most a quarter of the memory. It stands still while other heavy work runs or your apps are short of memory, and may take longer.
- **A file that needs more memory than a drill may use is skipped,** with the reason, and doesn't fail the drill.
- **A scheduled backup** waits up to 30 minutes for its turn, then runs anyway.

### Fixed

- **A restore drill could hang for good** after its container had ended.
- **A drill that a restart cut off** is shown as **Stopped**, not as running for ever, also those of earlier versions. Boatyard ends the drill when it stops itself, so nothing of it stays behind.

### Good to know

- An app without a memory limit of its own can still use up a small server.
- Builds of compose stacks on connected servers have no memory limit yet.

## 2.10.0 (2026-12-31)

Boatyard now goes by its current name only, and the build cache stays within its limit. Read "Before you update" if you still use names from before 2.8.0.

### Before you update

- **Only the current names count:** `boatyard.json`, `.boatyardignore`, settings and CI variables that start with `BOATYARD_`, the `boatyard` command and its `boatyard-…` downloads. Rename in your repositories and workflows what still used an earlier name in 2.9.0.
- **A server on 2.7.0 or older updates to 2.9.0 first,** then to this version.
- **A backup of Boatyard's own data from before 2.8.0** restores with 2.9.0; update after that. Backups of databases and volumes restore as always.

### New

- **A warning when a Tailscale sign-in isn't saved** on the server's disk. Such a device works until the next restart or update, and then has to be signed in again. The overview and Settings → Tailscale say so before that happens. The log also says when a device waits for someone to sign it in.

### Changed

- **Before an upgrade of the shared Postgres server,** Boatyard says about how long all shared databases will be away, and that the apps that use them report errors until then. Assistants get the same estimate and are told to pass it on. It goes by one real upgrade, so a faster or slower disk will differ.
- **The first daily cleanup after the update** brings the build cache under its limit. The next build of an app may take longer once.

### Fixed

- **The build cache could take several times its limit** (a tenth of the disk, 2 to 20 GB), because Boatyard didn't count or remove Docker's own unpacked copy of layers that images have too. Now it does, on every server.
- **Removing an old image** also removes the build cache that only this image had. Before, it stayed for days.
- **What a cleanup would free,** on a server's page and in `boatyard disk`, no longer includes old cache that newer builds still use, nor images that no registry has.
- **Upgrading the shared Postgres server, or going back to its old data,** could fail with "in use by another operation" because the panel was just reading the server's size. Nothing was changed, and a second try worked. Boatyard now waits for that.

## 2.9.0 (2026-12-30)

Postgres 18 for shared databases, and builds that print a lot no longer fail at the very end. There is nothing to do by hand after the update.

### New

- **Upgrade the shared Postgres server from 17 to 18**, with everything on it: Settings → Servers & updates → **Upgrade to 18…**. Assistants can do it too, after asking you. Nothing is upgraded until you say so.
- **All shared databases are away while it runs, and the apps that use them report errors until then:** up to a minute for a little data, minutes for more. 9 databases with 300 MB took two and a half minutes on a small server. Boatyard copies everything and compares both copies before it switches. If anything fails, the old version starts again.
- **The old data stays for 7 days.** You can go back to it in the same place, without what was written to any shared database since.

### Changed

- **A new shared Postgres server runs Postgres 18.** One that is there already stays on 17 until you upgrade it.
- **Text on a new shared server sorts the way people do.** Before, letters such as Ł, É and Ö came after z. Databases that are there already keep their order, also after an upgrade.
- **Earlier names of files, variables and the command go on working in this version too.** A later version won't know them, so rename them when you can.

### Fixed

- **A build that prints thousands of lines** no longer fails with "WaitDelay expired before I/O complete" after it has finished. Its log is saved much faster, and so the deploy ends sooner.
- **Stopping or deleting a shared bucket** while the storage server was down could fail with "its key can't be closed" and leave the key open. Boatyard now waits until the storage server answers.
- **Restoring a backup in place** failed on Postgres databases that sort text with ICU, and changed nothing. It works now.
- **Updating from 2.7.0 straight to this version** keeps connected assistants and CLI sign-ins. With 2.8.0 they had to connect again.
- Shared databases show the Postgres version they really run on, and restore tests use that version.

### Before you go back to an older version

Once the shared Postgres server is on 18, stay on 2.9.0 or newer. An older version doesn't know where the upgraded data is if it ever has to make the server's container anew.

## 2.8.0 (2026-12-30)

Your server's own folders, containers, volumes and service get the name Boatyard, once, during this update. **Sites and apps are away while it runs:** about 10 seconds on a small server, a minute or two with dozens of services, so pick a quiet moment. No data is copied or changed. If any part of it fails, or the power does, the server goes back to version 2.7.0 by itself.

### After the update

- **Sign in to the panel again, and connect your assistants again.** Deploy tokens and API tokens go on working.
- Your own scripts on the server need the new names: the folder `/opt/boatyard`, the settings in `/etc/boatyard/boatyard.env`, `boatyard.service`, the containers `boatyard-caddy`, `boatyard-postgres` and `boatyard-storage`, and container labels that start with `dev.boatyard.`.
- **If a firewall such as ufw runs on the server,** let the Docker network `boatyard` reach port 7171, as its rule did for the network before. Without it the panel's domain doesn't answer.

### Changed

- **Your DNS records and Cloudflare Tunnel** follow by themselves: their notes and the tunnel's target get the new name.
- Versions before this one can't be installed over it any more.

## 2.7.0 (2026-12-30)

This version brings the name **Boatyard**. Only the name changes: your apps, data, backups, domains and sign-ins stay as they are.

### Changed

- **The name is everywhere you look:** the panel, the `boatyard` command, the docs, the website and notifications. An instance you named yourself keeps its name.
- **The stack file is `boatyard.json`,** and settings and CI variables start with `BOATYARD_`.
- The repository and website are at [github.com/szydlovski/boatyard](https://github.com/szydlovski/boatyard) and [szydlovski.github.io/boatyard](https://szydlovski.github.io/boatyard/).

## 2.6.2 (2026-12-30)

Five rare ways to lose data or get stuck, closed: around backups, compose stacks and Tailscale. There is nothing to do by hand after the update.

### Fixed

- **A backup and a restore of the same service wait for each other.** Before, a backup made during a restore could hold half of the data and still count as good. Other services' backups go on meanwhile.
- **Two storage locations with the same bucket and folder** deleted each other's copies. Boatyard refuses the second one. If you already have two, a copy stays until the rules of both are done with it.
- **Two compose stacks whose project, environment and name join into the same text,** such as `shop` / `eu-production` and `shop-eu` / `production`, shared their containers and data. Boatyard refuses the second one. If you already have such a pair, deleting one keeps the volumes.
- **Start, Restart and Deploy of a compose stack** first remove unfinished containers that a failed deploy of an older version left. Before, two databases could run on the same data.
- **Tailscale with an OAuth client:** when Tailscale didn't answer while a device signed in, deploys and a restart of Boatyard could hang. Boatyard now gives up after a minute and tries again.

## 2.6.1 (2026-12-30)

Safer stacks, backups and restores. This version fixes problems that could mix up two stacks or lose data in rare cases, so please update. Afterwards, deploy again any compose stack that shares a service name, such as `db`, with another service in its environment.

### Do this after the update

- **Two compose stacks in one environment that both have a service called `db`, for example,** could get each other's connections. Each now reaches its own, but a running stack gets this only with its next deploy.
- **Look at Needs attention.** It may list databases and folders that your backup jobs leave out. Jobs set to **Everything** include them from the next run on.

### New

- **A stack deploy that fails, or that you cancel, puts the previous version back.** Before, the whole stack could stay down, its database included.
- **Backups see more:** databases that an app made itself on a Boatyard database, and `postgres` when it holds tables.
- **Folders a stack writes to beside its file**, such as `./data`, can be backed up and restored like volumes.

### Fixed

- **Restart on something that is stopped starts it.** Before, the app ran, but its site kept saying that the service is stopped.
- Deleting a service that was to take over a running stack, but was never deployed, no longer takes that stack down.
- A volume is only emptied for a restore once its backup has been read to the end and there is room for it.
- Backing up a volume no longer fills Docker's log, and restoring MySQL no longer fills the disk.
- MongoDB documents that today's rules refuse are restored too, and a restore that loses documents fails instead of reporting success.
- When a Postgres restore can't save what it replaces, it says so, and that data isn't deleted later.
- MySQL and MariaDB in a stack without root's password: a backup that can't be loaded is refused before anything is emptied.
- A new MySQL or MariaDB service called `mysql` can be restored from its backups.
- Restarting right after connecting to Boatyard Bridge could make Boatyard stop over and over.
- Pages no longer wait for Cloudflare when it doesn't answer.

### Works differently

- **A MySQL restore isn't written to its binary log**, so a replica of that database doesn't get it.

## 2.6.0 (2026-12-29)

Your own domains on Tailscale: point any domain at a service that only your devices open, with HTTPS and without signing another device in. This version also closes several security gaps, so please update. There is nothing to do by hand, unless a `boatyard.json` of yours builds from another repository.

### New

- **Any domain, only for your devices.** Add it on a service's Domains page, under Tailscale. Boatyard makes the DNS record and the HTTPS certificate through your Cloudflare connection.
- **Open on Tailscale only** moves a public domain there. **Make it private only** does that for all of a service's domains.
- **A domain for another device**, such as the pages of a NAS: Settings → Tailscale → **Domain for a device**.
- **In a terminal**: `boatyard domains add <service> <domain> --tailscale` and `boatyard tailscale domain add <domain> <device:port>`. Assistants can do both.

### Security

- **An app gets only the Tailscale devices you gave it**, checked more strictly.
- **Signing out everywhere, or removing a sign-in provider, also disconnects the apps** that were connected through it. Open terminals and live pages end too.
- **A repository's `boatyard.json` has less reach**, as described below.
- Secrets are hidden in more places when viewers and assistants export an environment.

### Works differently

- **A `boatyard.json` builds only from its own repository**, and pulls private ghcr.io images only from the same owner. For anything else, take the service out of the file and set it up in the panel. For another owner's images, a ghcr.io login under Registries works too.
- **Make it private only** used to remove a service's domains. Now it keeps them, on Tailscale only.
- The private address that signs in as its own device is now called **A device of its own**. Existing ones keep working. Use it for a database, or when Tailscale's rules must tell services apart.
- **Going back to a version before 2.6** stops domains on Tailscale until you update again.

### Good to know

- All these domains share the server's one Tailscale address, so whoever may reach the server there can open all of them.
- The names and the address can be looked up by anyone, but only your devices can open them.
- A bucket's public files now also open at its private address.

## 2.5.0 (2026-12-29)

Boatyard can join your Tailscale network, the private network between your own devices. Backups go straight to a NAS at home, and the panel or a service can have an address only your devices open. It is off until you turn it on, and there is nothing to do after the update.

### New

- **Join your Tailscale network** under Settings → Tailscale, or with `boatyard tailscale`. Sign in with a link. There is nothing to install on the server.
- **Backups straight to a NAS at home.** Use its Tailscale name in a storage location. It needs no public address, no open port and no machine in between.
- **The panel at a private address**, which only your own devices open.
- **Private services.** A site, app, bucket, stack or database gets its own private address, on its Domains tab under Tailscale. **Make it private only** takes its public addresses away.
- **Apps can use a device on your network**, such as files on the NAS. Through Boatyard they reach only the devices and ports you name.
- **Access rules written for you.** Paste them into Tailscale, and even a hacked server reaches only what you chose.
- **All domains on the project page.** The list of services shows every address each one answers on, with a link. Redirects say where they lead, and a domain that isn't live yet says **not deployed**. The search box finds services by domain too.

### Works differently

- **Boatyard's program is bigger**: 20 MB to download instead of 13, and 52 MB on disk instead of 34.
- **Going back to a version before 2.5** stops private addresses and the apps' access to devices.

### Good to know

- Access goes over TCP, which covers S3, SFTP, web pages and databases. Windows shares and NFS folders can't be mounted this way.
- If the server itself, or the machine it runs on, is on Tailscale too, apps may have another way to your devices that Boatyard doesn't control. The Tailscale page of the docs explains it.

## 2.4.0 (2026-12-29)

Backups you can rely on: a restore can be undone, new databases are covered by themselves, and a backup that doesn't happen no longer goes unnoticed. Your backup jobs stay as they are. After the update, look at Needs attention: it now lists databases your jobs leave out, and paused jobs.

### New

- **Undo a restore.** What a restore replaces is saved first and stays for a week on the Backups page, marked "before a restore". **Undo restore…** brings it back.
- **A broken backup no longer costs you the database.** Boatyard loads a backup next to the live database and checks it. Only then does it replace anything. If something fails, your data stays or is put back.
- **Everything, also what is added later.** Tick it in a service's backup job, and new databases and volumes are backed up without asking.
- **See what isn't backed up.** Databases a job leaves out and paused jobs show under Needs attention. **No backups needed** ends the reminder.
- **Missed backups are made up for.** If the server was off at the hour, the backup runs about ten minutes after Boatyard is back, not a day later.
- **An alert after 26 hours without a good backup**, whatever the reason. It goes wherever your alerts go, also through Boatyard Bridge.

### Better

- **Backups over 5 GB reach S3 storage.** They are sent in parts, and a part that fails is sent again on its own.
- **Expired backups are really deleted** in buckets that keep versions, such as Backblaze B2. Until now they were only hidden and still took paid space. What was hidden before goes too, once it is past every keep rule.
- **An idle shared Postgres uses less CPU.** Servers made before 2.0 get the lighter health check.

### Works differently

- **A restore needs more disk space**: room for a second copy of the database, and for the copy it keeps. Without it, untick **Keep a copy of what is there now**.
- **The shared Postgres restarts once**, if it was made before 2.0. It happens in the hour set for automatic updates and cuts its databases off for a few seconds. An app that doesn't reconnect by itself needs a restart then.
- Assistants set up new backup jobs with everything included.

### If you want them

- Tick **Everything** in the jobs you already have.
- If a storage location says that expired backups still take room, allow its key to list and delete file versions.

## 2.3.0 (2026-12-28)

Servers no longer fill up on their own: the daily cleanup keeps up with frequent deploys, compose stacks can't write endless logs, and each server's page shows what takes the space. There is nothing to do by hand. The first cleanup runs 15 minutes after the update and may free a lot.

### New

- **See what fills the disk.** Each server's page lists volumes, images, build cache, containers and logs, and Boatyard's own files. Open a line for the biggest items and the services they belong to. In a terminal: `boatyard disk`, and `boatyard disk clean` to clean up now.
- **A limit on the logs of compose stacks.** Each container keeps up to 30 MB, as apps already do. A stack that sets its own log size or sends its logs elsewhere stays as it is. Stacks that already run get the limit with their next deploy.

### Better

- **The build cache has a limit**: a tenth of the disk, from 2 to 20 GB. What was unused the longest goes first. Before, only what was unused for a week was removed, so frequent deploys could fill the disk.
- **Old downloaded images are removed too.** The one that runs and the two before it stay. Images that Boatyard didn't bring, and those their registry no longer has, are never removed.
- What a cleanup freed is now measured on the disk. It used to be an estimate, and often wrong.

### Works differently

- **The first deploy of an app after the update can be slower**, because the cleanup may have removed its old build cache.
- **Disks look a little less full than before**, also to the disk space alert. Space the system keeps for itself no longer counts as used, as in `df`.
- **A stack's next deploy recreates its containers once**, to give them the log limit. Data stays.

## 2.2.0 (2026-12-27)

For people who run more than one Boatyard: Boatyard Bridge, a small separate app, shows all of them in one place and tells you when one goes quiet. Without Bridge nothing changes and nothing is sent. There is nothing to do after the update.

### New

- **Connect to Boatyard Bridge.** Paste a join code under Settings → Boatyard Bridge, or run `boatyard bridge join <code>`. Boatyard shows what it is going to send before it connects.
- **What it sends**, every 30 seconds: servers and how busy they are, services and their state, backups, domains, what needs attention, and alerts. Never variables, service settings, logs or passwords. Bridge can't change anything in Boatyard.
- **Send notifications through Bridge.** A switch that shows once you are connected, off by default. An alert that Bridge doesn't take within two minutes is sent by this Boatyard itself, so keep a channel set up here too.
- To set up Bridge, see Boatyard Bridge in the documentation. It belongs on a small server away from the ones it watches.

### Better

- **Development builds know what they are.** A build that isn't a release says so, and it is only offered releases that are not older than itself.

## 2.1.0 (2026-12-27)

Alerts now cover every server, not only the main one. Settings and history stay as they are. Your other servers update by themselves within a few minutes, and their alerts start then.

### New

- **Alerts for every server.** A full disk, high CPU or memory and containers that keep restarting are reported on all your servers. The alert names the server and links to its page.
- **History for services on other servers.** Their CPU and memory show on the service's **Observe** tab and on the server's page. Both stayed empty before.

### Better

- A server that was cut off sends the figures of the last hour once it is back, so the charts have no gap. Late figures raise no alerts.
- Two folders on the same disk raise one alert, not two.
- The overview and agents over MCP now show the same list of what needs attention.

### Works differently

- **The alert for a server that goes offline is on by default.** If you saved your alert settings in 2.0, they stay as you saved them. To get this alert, check that **Servers that go offline** is ticked under Settings → Alerts.

## 2.0.0 (2026-12-23)

Settings, services and history are taken over. There is nothing to do, unless a compose stack uses a GPU, mounts `./` or needs a rare option (see Works differently). The next deploy of an app without a Dockerfile builds everything again.

### New

- **Backups in several places.** Copy them to S3 buckets, a NAS or server over SFTP, or a mounted folder, each with its own rule for how long to keep them. Bucket files can be backed up too. Add places under Settings → Backups.
- **Move a service to another server with its data.** Everything is copied and compared first. If anything fails, it starts again where it was.
- **Database upgrades.** Take Postgres, MySQL or MariaDB to a new major version with its data. The database is down during the copy, and the old data stays for 7 days.
- **Databases out of compose stacks.** Turn a Postgres, MySQL or MariaDB into a service of its own, with its data. A compose file in Git is yours to change; Boatyard shows how.
- **Shared buckets.** Many buckets on one storage server, each with its own key.
- **Protected domains.** Ask for a password or a Boatyard sign-in, allow only some addresses, keep paths such as webhooks open.
- **Redirects and headers.** Add www and redirect it in one click, set response headers, turn on strict HTTPS.
- **Uptime checks.** Turn them on for a domain: every minute, with an alert after three failures and 30 days of history.
- **More alerts.** Offline servers and certificates about to run out, also on Discord and Telegram.
- **Release notes.** See what a version changes before you update, and once after. In a terminal: `boatyard update --check`.
- Delete a whole project with its services, under its Settings.

### Better

- **No more blank pages.** Every page shows its outline at once, and one unreachable server no longer holds up the rest. On a weak connection the first visit takes a third of the time.
- **Safe to interrupt.** After a crash or power cut, Boatyard goes back to the version that worked and finishes or cleans up what was cut off.
- **Steadier sites.** A stack no longer loses its connections when another service is deployed, and a stopped proxy comes back within seconds.
- **Faster rebuilds.** Changing a variable no longer installs an app's packages again. If the packages need a new variable, choose Rebuild from scratch.
- **Better on a phone.** Solid bars, bigger buttons, dialogs that stay above the keyboard.
- Idle databases use less CPU, from their next deploy.
- Apps without a Dockerfile also build where Docker was first installed before version 29.
- Services on a server that can't be reached can be deleted.
- **Raw .env keeps every value.** Check values with quotes, backslashes or line breaks: older versions added backslashes.
- Two people can edit at once without undoing each other.
- Deploying and copying work when you open the panel by the server's address, without HTTPS.

### Works differently

- The major version of a Postgres, MySQL or MariaDB can't be changed in its settings any more; use Upgrade.
- A domain listed by name always wins over a wildcard that covers it.
- `boatyard.json` refuses unknown fields inside `domains`, so a typo can't leave a domain open.
- Backups kept on this server are counted for each database or volume, not for each run.
- A compose stack with a GPU, its own runtime or security profile, its whole folder mounted writable (`./:/app`) or a rarer option needs **Allow host access** to deploy again. The error says why, and the running version stays up.
- A server can't be removed while something still runs on it.
- **Going back to 1.6.4 opens protected domains to everyone**, because it doesn't know passwords, sign-ins and address lists. Boatyard says so and asks first. Don't save backup or storage settings there: it would drop the new places.

### If you want them

- Alerts for offline servers and certificates are off. Tick them under Settings → Alerts.
- To copy backups to a NAS, follow "Try your NAS" in the documentation.

## 1.6.4 (2026-12-18)

- Private repositories of your organizations work: connecting GitHub now offers to make Boatyard's GitHub App installable on other accounts.

## 1.6.3 (2026-12-17)

- Fixed: the restore drill of a TimescaleDB backup kept in a bucket could fail because the test server starts slowly.
- A restore whose file arrives cut short now says why.

## 1.6.2 (2026-12-17)

- Fixed: the restore drill failed for TimescaleDB databases with background jobs.

## 1.6.1 (2026-12-17)

- Fixed: a database that runs its own image, such as TimescaleDB, is now restore-tested on that image instead of plain Postgres.

## 1.6.0 (2026-12-17)

- **Back up only an app's SQLite database.** Boatyard copies the file safely while the app runs, tests the copy, and restores it without touching the volume's other files. The panel finds the files and offers them.

## 1.5.0 (2026-12-16)

- **Move running services in.** A service can use Docker volumes and networks that already exist, and a compose stack can take over a running one under its own name.
- **Get a certificate before you switch a domain over.** Use Get certificate now on the service's domains, so a live site moves without a gap in HTTPS.
- **Private registries.** Logins are checked when you save them and used for every pull.
- **Deploy from CI with a limited token.** A deploy token can deploy only the services you pick.
- A registry that refuses a login now fails the deploy. Before, an old local copy could run instead.
- The installer can use other ports, and stops when something else already has them.

## 1.4.2 (2026-12-16)

- Static sites answer 404 for unknown paths, unless you turn on the single-page app option. Before, they could answer with the home page.
- Switching a service from an upload to a Git repository turns on deploy on push.

## 1.4.1 (2026-12-13)

This version is mostly about security. Update if you run projects of different people on one server.

- Services reach only their own environment, also across servers.
- Compose files are checked the way Docker reads them, which closes ways to reach the server.
- Read-only sign-ins no longer see compose files written in the panel or the alert webhook's address.
- Single sign-on sessions last 12 hours and end when the person's groups change.
- Scripts run by assistants have a memory limit, so they can't take Boatyard down.
- New command `boatyard update`.
- Fixed: the installer failed on servers without Docker.
- Fixed: a rollback could bring back settings that `boatyard.json` had replaced.

## 1.4.0 (2026-12-13)

- **Read-only access.** Give people, tokens and assistants a sign-in that can look but not change, with secret values hidden.
- **An environment that follows `boatyard.json` is managed by that file.** Its services change in the repository, not in the panel. Deploys, restarts, logs, backups and variables work as before.
- Shared Postgres, compose stacks and log history work for services on other servers.

## 1.3.1 (2026-12-13)

- Assistants can have secrets and key pairs made on the server, without ever seeing them.
- References to variables that don't exist are reported before a deploy.
- Uploads skip what `.gitignore` lists, and `.env` files.
- The overview says which databases and buckets have no backups.
- Projects are sorted by last change.
- Services made from Git deploy on push unless you turn it off.

## 1.3.0 (2026-12-13)

- **Shared Postgres.** Small apps can share one Postgres server, each with its own database and login, instead of running one each. It is the default for new Postgres databases.

## 1.2.2 (2026-12-13)

- Names that point at the server but belong to no service get an empty 404, so nobody can tell that Boatyard runs there.

## 1.2.1 (2026-12-13)

- Generated secrets can have a format and a length.
- `boatyard deploy <service> --dir <folder>` uploads a folder and deploys it.
- New buckets work with S3 clients that can't set a region.
- Services can shut down more gently, and the log says when one had to be stopped by force.
- Adding a domain from another Cloudflare account than the tunnel's shows a warning.

## 1.2.0 (2026-12-12)

- Deploy steps are easier to follow, also on a phone.
- Assistants connected over the web no longer time out on long deploys.

## 1.1.0 (2026-12-12)

- **Drop.** Drag a folder or a .zip into the panel and it becomes a website.
- **Static sites and compose stacks can run on other servers.** Moving a service warns about data that stays behind.
- Servers can be renamed, and servers on the same home network connect to each other directly.
- Security: apps can no longer reach the proxy's settings, other projects' databases or the server itself. A compose file that needs access to the server must be allowed in the panel.
- Security: previews leave secrets out unless you set them.

## 1.0.3 (2026-12-12)

- Platform addresses work through a Cloudflare Tunnel, and your own domains under the platform domain keep their DNS records.
- A static site without a domain gets an address by itself.

## 1.0.2 (2026-12-12)

- Assistants can create a service from a folder on your computer.
- Error messages and alerts are clearer.

## 1.0.1 (2026-12-12)

- **An update page** with the release, automatic updates and what's installed.
- Three new themes: Neon, Ivory and Lagoon.
- Assistants can deploy a folder from your computer.
- `boatyard domains` adds, lists and removes domains.

## 1.0.0 (2026-12-12)

- **Restore drills.** Every backup is restored into a throwaway container each week, and you get an alert when one doesn't come back.
- **Traffic.** Requests, errors, response times and visitors per service, with no tracking code.
- **Install with one command.**
- **Automatic updates**, only when the last restore drill passed and a fresh backup succeeded.
- A calmer panel: fewer tabs, search with Ctrl K, and settings in one place.
