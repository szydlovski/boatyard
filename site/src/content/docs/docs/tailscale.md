---
title: Tailscale
description: Reach a NAS at home, open the panel and services only from your own devices, and let apps use devices on your private network.
---

[Tailscale](https://tailscale.com) is a private network between your own devices, wherever they are. Passify can join yours as one more device. Nothing has to be open on the internet for that, on the server or at home, and you install nothing on the server: Tailscale is built into Passify.

It is off until you turn it on, and Passify works the same without it. You need Passify 2.5 or newer and a Tailscale account.

## Join

**Settings → Tailscale**, pick a name for the server, and choose how it signs in:

- **With a link.** Press **Connect**, open the link and sign in. The quickest way to try it. Every private service is a device of its own and needs the same once, and Tailscale asks again after about six months unless you turn off key expiry for the device under **Machines** in its admin console.
- **With a key**, best for keeps. Everything joins by itself and never signs in again:
  1. In Tailscale's **access controls**, add the tag: `"tagOwners": {"tag:passify": ["autogroup:admin"]}`.
  2. Under **Settings → Trust credentials**, make an OAuth client with only **Auth Keys: write** and that tag.
  3. Paste its secret in Passify. It is stored encrypted and never shown again.

  A plain auth key works too, but expires within 90 days, and private services added after that can't join.

From a terminal: `passify tailscale on`, and `passify tailscale key` for a key.

## Back up to a NAS

With the server connected, a device there works by its name: add a [storage location](/docs/backups/#storage-locations) with the NAS's Tailscale name as the SFTP host, or in the S3 endpoint, such as `http://nas:9000`. Plain `http://` is fine here, because Tailscale encrypts the way.

A mounted folder (SMB, NFS) can't go over it: the mount belongs to the server's system, not to Passify.

## The panel, only from your devices

Tick **Open this panel there too**. It answers at the server's name on your network, and you still sign in. To close its public address, first check that the private one opens, then remove the panel's domain under **Settings → Domains**.

## Private services

On a service's **Domains** page, under **Tailscale**, tick **Private address**. It becomes `<service>-<environment>-<project>` on your network, or the name you choose. Websites open in the browser; a database answers on its own port, with the same login.

A private address doesn't close the public ones. **Make it private only** takes the service's domains and published ports away.

### HTTPS

Addresses open over `https://` when **HTTPS certificates** are on under **DNS** in Tailscale's admin console, and over `http://` until then, which Tailscale encrypts on the way. Names with a certificate appear in public certificate logs, so don't put a secret in one.

## Let an app use a device

Under **Devices it may connect to**, name the device and the port, such as `nas` and `9000`. The app then connects to `nas:9000`. Passify opens no other device or port for it, and nothing for services without such a list.

That holds for the way through Passify. If the server itself, or the computer or router it sits behind, is on Tailscale too, apps may reach your devices that way as well, as they could before. A rented server on its own doesn't have such a way.

This works on every server of yours, and only over TCP: no UDP, and no SMB or NFS mounts.

`passify.json` can't hold these settings: whoever can push to the repository would get at your devices. In an environment that follows such a file, you can still change them in the panel. Previews never get them.

## Keep a hacked server out of your home

Tailscale lets every device reach every other one until you say otherwise. Passify only opens what you name, but someone who takes over the whole server gets around Passify. Tailscale's own rules stop them there.

**Settings → Tailscale** writes those rules for you, from the locations and devices you use: your devices reach everything, Passify reaches the NAS on the ports it needs, and nothing else. Paste them in Tailscale's **access controls**. Two things to know:

- Rules only add up. The default rule that allows everything has to go, or the others mean nothing. If you have rules of your own, merge them.
- They apply to the tag. A server that signed in with a link counts as you: give it the tag under **Machines**, or join with an OAuth client.

Look again after you add a location or a device: it needs a rule too.

## Turn off, disconnect, restore

- **Turn off** keeps the sign-in, and **Connect** brings everything back.
- **Disconnect** signs all of it out and forgets the key.
- Tailscale keeps listing devices that signed out, or whose service is gone, as expired. Remove them under **Machines**; while the old one is there, a new one with the same name gets a number (`wiki-1`).
- Backups of Passify hold the settings and the key, not the sign-in. After a restore on a new server, devices join again by themselves with an OAuth client, or show their links again.

## Good to know

- Requests to private addresses are not counted in [traffic](/docs/observability/).
- Domain protection (passwords, allowed addresses) belongs to domains. A private address is open to every device your Tailscale rules let in.
- A shared database has no private address; a dedicated one can.
- Each private service adds a device to your Tailscale plan and takes some memory on the server.
