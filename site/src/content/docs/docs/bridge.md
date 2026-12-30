---
title: Boatyard Bridge
description: One place to watch several Boatyard instances, which tells you when one of them goes quiet.
---

Boatyard Bridge is a separate app for people who run more than one Boatyard. It shows all of them on one screen and tells you when one stops reporting, which an instance can't do about itself.

It only looks. The instances report to Bridge; Bridge holds no keys to them and can't deploy, restart or change anything.

You need Boatyard 2.2 or newer on the instances, and a small Linux server for Bridge.

## Where to run it

Somewhere else than the servers it watches, best with another provider. If they share a machine, they go down together and nobody tells you. A server with 256 MB of memory is enough, and it doesn't need Docker.

Your instances must be able to reach it over HTTPS, and you need to open it in a browser. Plain HTTP works only for private addresses, such as a home network.

## Install

On Ubuntu, Debian, Alpine or any other Linux with systemd or OpenRC:

```sh
curl -fsSL https://raw.githubusercontent.com/szydlovski/boatyard/main/scripts/install-bridge.sh | sudo BRIDGE_URL=https://bridge.example.com sh
```

Without `curl`, use `wget -qO-`. As root without `sudo`, put the settings right before `sh`. At the end it prints the token to sign in with.

This sets up `/usr/local/bin/boatyard-bridge`, a service named `boatyard-bridge` with a user of its own, its settings in `/etc/boatyard-bridge.env` and its data in `/var/lib/boatyard-bridge`.

### HTTPS

Bridge listens on `127.0.0.1:7272` until you choose one of these:

- **A tunnel or web server on the same machine**, such as Cloudflare Tunnel, Caddy or nginx. Point it at `http://127.0.0.1:7272` and set `BRIDGE_TRUSTED_PROXIES=127.0.0.1`, so sign-in attempts are counted per visitor.
- **A certificate of your own.** Bridge serves HTTPS itself and picks up a renewed certificate within a minute:

  ```sh
  BRIDGE_LISTEN=[::]:8443
  BRIDGE_TLS_CERT=/etc/boatyard-bridge/cert.pem
  BRIDGE_TLS_KEY=/etc/boatyard-bridge/key.pem
  ```

  The user `boatyard-bridge` must be able to read both files. With OpenRC, use a port above 1023.

### Settings

They are in `/etc/boatyard-bridge.env`. Restart the service after a change (`systemctl restart boatyard-bridge` or `rc-service boatyard-bridge restart`).

| Setting | Default | |
|---|---|---|
| `BRIDGE_URL` | The address in your browser | The public address, `https://…` |
| `BRIDGE_LISTEN` | `127.0.0.1:7272` | Address and port |
| `BRIDGE_TLS_CERT`, `BRIDGE_TLS_KEY` | | Certificate and key files, to serve HTTPS itself |
| `BRIDGE_TRUSTED_PROXIES` | | Addresses of proxies in front of it, with commas |
| `BRIDGE_REPO` | `szydlovski/boatyard` | GitHub repository that updates come from |
| `BRIDGE_DATA` | `/var/lib/boatyard-bridge` | Where everything is kept |

## Add an instance

1. In Bridge, press **Add instance** and copy the join code. It works once, for an hour.
2. In that Boatyard, open **Settings → Boatyard Bridge** and paste it. Boatyard shows what it is going to send before it connects.

Or in a terminal: `boatyard bridge join <code>`.

Each instance reports with a token of its own. **Disconnect** in the instance, or **Remove** in Bridge, ends it and deletes what Bridge has about that instance.

### What it gets to know

Every 30 seconds: the instance's name, version and panel address; its servers and how busy they are; its services with their state, addresses, last deploy, CPU and memory; what needs attention; how backups are doing; sites that are down and certificates; and its alerts.

Never variables, service settings, compose files, logs, tokens, passwords or backup keys.

Only the main server of an instance reports. Its [other servers](/docs/multi-server/) report to that one, so they don't need to reach Bridge.

## Notifications

Add at least one place under **Settings → Notifications** in Bridge: Web Push, email, Discord, Telegram or a webhook. They work as [in Boatyard](/docs/alerts/#where-they-go). Web Push needs HTTPS.

**An instance goes quiet.** Bridge tells you when one hasn't reported for two minutes, once a day while that lasts, and when it is back. If all of them go quiet at once, you get one alert, since the likely cause is Bridge's own connection.

**The instances' own alerts**, such as a failed deploy, are listed in Bridge but still sent by each instance. To have Bridge send them, tick **Send notifications through Bridge** in that Boatyard, under **Settings → Boatyard Bridge**. Keep a channel in the instance too: an alert that Bridge hasn't taken within two minutes goes out from there, and so do all of them while Bridge has nowhere to send them.

## Sign in

The token always works. Print it on the server with `sudo cat /var/lib/boatyard-bridge/access-token`. To replace it, delete that file and restart the service.

Under **Settings → Sign-in** you can add your own provider (OpenID Connect), with groups that may only look. Its redirect address is `https://bridge.example.com/api/v1/auth/oidc/callback`.

## Update

Bridge looks for a new version once a day. **Settings → Update** shows what changed and has a button to install it. That takes a few seconds and works from a phone. If the new version doesn't start, the one before it comes back with its data, and the page says why.

The button doesn't need root: the new version goes to `/var/lib/boatyard-bridge/update`, and the installed `/usr/local/bin/boatyard-bridge` starts it from there. So `boatyard-bridge version` in a terminal still names the installed one.

You can also run the install command again. It checks the download, keeps your settings and data, and puts the old version back if the new one doesn't start. `BRIDGE_VERSION=0.1.0` picks a version. Do this when the release notes ask for it, since the button doesn't change the service itself.

## Back up

Copy `/var/lib/boatyard-bridge` while the service is stopped. Without a copy you lose the history and the settings; the instances have to join again with new codes.

## Remove

```sh
sudo systemctl disable --now boatyard-bridge   # Alpine: rc-service boatyard-bridge stop; rc-update del boatyard-bridge
sudo rm -r /usr/local/bin/boatyard-bridge* /etc/boatyard-bridge.env /var/lib/boatyard-bridge
sudo rm -f /etc/systemd/system/boatyard-bridge.service /etc/init.d/boatyard-bridge
```

Disconnect the instances first, or they say after ten minutes that Bridge doesn't answer.
