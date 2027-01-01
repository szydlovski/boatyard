# What's new in Boatyard Bridge

One section per version, newest first. A release (tag `bridge-v…`) can't be
published without its section.

## 0.2.1 (2027-01-01)

Bridge finds its updates on servers that share their address with others.

- **Updates on shared addresses.** GitHub answers only so many questions an hour from one address. Where many servers share one, Bridge was told "HTTP 403" and never offered an update. It now finds new versions another way, and so does `scripts/install-bridge.sh`.
- **A message that says what happened.** If GitHub still doesn't answer, Bridge says why and when to try again.

**To do by hand**

- If your Bridge 0.2.0 shows this error, run `scripts/install-bridge.sh` once. Later updates work with the button again.

## 0.2.0 (2026-12-31)

Bridge now carries the name Boatyard everywhere, and one busy instance can no longer fill its storage.

- **One name.** The program, its service, its settings and its data folder are all called `boatyard-bridge`.
- **A limit for each instance.** Bridge keeps only so much history and so many past alerts from one instance, the newest first, so that a single one can't push out the others.

**To do by hand**

- Everyone signs in again once.
- A Bridge 0.1.0 can't update itself to this version with its button. Install this one with `scripts/install-bridge.sh`; to keep the instances and the history, move the old settings and data folder over first.

## 0.1.0 (2026-12-27)

The first version. Boatyard Bridge shows several Boatyard instances in one place and tells you when one of them goes quiet. It runs apart from them, so it is there when a server isn't. It needs Boatyard 2.2 or newer on the instances.

- **Overview.** Every instance with its services, servers, fullest disk and last backup, and what needs attention across all of them.
- **One instance in detail.** Its servers with 30 days of history, services, backups, domains and recent alerts, and a link into its panel.
- **All services** in one list to search and filter.
- **Silence is noticed.** An alert when an instance hasn't reported for two minutes, and one when it is back. If all go quiet at once, you get a single alert.
- **Notifications through Bridge**, if you turn that on in an instance. If Bridge doesn't take an alert within two minutes, the instance sends it itself.
- **It only looks.** Instances report to Bridge, and it can't change anything in them. It never gets variables, logs or passwords.
- **Updates with a button.** Bridge says when a new version is out and what changed, and installs it. If it doesn't start, the previous one comes back with its data.
- Sign in with a token or your own sign-in provider, with a read-only role. Works on a phone, with push notifications.

Install it with `scripts/install-bridge.sh` on any small Linux server, outside the ones it watches. The guide is in the documentation under Boatyard Bridge.
