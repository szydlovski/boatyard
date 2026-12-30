---
title: Updates
description: Update Boatyard from the panel, or let it update itself safely.
---

**Settings → Servers & updates** shows when a newer release is out and installs it: download, checksum, a `--version` check, swap, restart. If the new version doesn't start, the previous one comes back by itself: within about half a minute when it fails at once, otherwise after its third failed start. While it restarts, the panel shows an **Updating** screen and reloads by itself.

## What a new version changes

The update page (**Settings → Servers & updates → Updates**) lists what every
version between yours and the newest one changed. From a terminal:

```sh
boatyard update --check    # only show what's new
boatyard update            # show it, then install the latest release
boatyard update 2.0.0      # a certain version
```

After an update, each person sees the notes once. **What every version changed**
on the update page keeps them all. The notes are part of Boatyard, so they show
without internet and for a version installed from a file.

## Automatic updates

Tick **Install new releases automatically** and pick an hour. Once a day in that hour Boatyard installs a new release, but only when:

- nothing is running,
- the last [restore drill](/docs/restore-drills/) passed, and
- a fresh backup of Boatyard succeeded right before.

Otherwise it waits a day and says why, and alerts once per version.

An update waits for operations that began while it was downloading. When they
take too long, nothing is installed and it says so.

Agents on other servers follow the main server's version by themselves. Development builds never update themselves.

## By hand

Running the installer again upgrades in place:

```sh
curl -fsSL https://github.com/szydlovski/boatyard/releases/latest/download/install.sh | sudo bash
```

The old binary stays as `/opt/boatyard/boatyard-server.prev`, and comes back by itself when the new one doesn't start.

## Going back to an older version

:::caution
Before 2.0.0, Boatyard knows no protected domains: going back to 1.6.4 opens every domain with a password, a sign-in or an address list to everyone.
:::

An older version ignores settings it doesn't know. Boatyard refuses to install one until you confirm, and names the domains and services it concerns. In the panel, choose **Install from file…** and confirm; or:

```sh
boatyard update 1.6.4 --older     # from a terminal
… | sudo bash -s -- --version 1.6.4 --older     # with the installer, on the server
```

Don't save a service, a backup or a storage setting on the older version: that drops the settings it doesn't know for good.

## From Passify to Boatyard

Boatyard was called Passify. A server that runs Passify updates to Boatyard like to any other version: nothing moves, and nothing has to be set up again. These old names go on working:

| Old name | New name |
| --- | --- |
| `passify.json`, `.passifyignore` | `boatyard.json`, `.boatyardignore`. Rename them in your repository when you like: an environment that follows the file finds it under either name |
| `PASSIFY_TOKEN`, `PASSIFY_SERVER` and every other `PASSIFY_…` variable | `BOATYARD_…`; when both are set, the new one counts |
| The CLI's saved sign-ins and a folder's `.passify/link.json` | read until the new CLI saves its own |
| `passify-linux-amd64` and the other downloads of a release | `boatyard-…`; each release carries both |

On a server that was set up as Passify, the installer keeps the old paths, also when it runs again: the program is `/opt/passify/passifyd`, its settings are in `/etc/passify/passify.env`, and the service is `passify`. Read those where these docs say `/opt/boatyard/boatyard-server`, `/etc/boatyard/boatyard.env` and `boatyard`.

Some names stay the same on every server, new ones included, because running services depend on them: containers such as `passify-caddy`, the `passify` network, `passify_…` volumes, `dev.passify.…` labels and the `X-Passify-…` headers.
