---
title: Tailscale
description: Reach a NAS at home, open the panel and services only from your own devices, and let apps use devices on your private network.
---

[Tailscale](https://tailscale.com) is a private network between your own devices, wherever they are. Boatyard can join yours as one more device. Nothing has to be open on the internet for that, on the server or at home, and you install nothing on the server: Tailscale is built into Boatyard.

It is off until you turn it on, and Boatyard works the same without it. You need Boatyard 2.5 or newer and a Tailscale account.

## Join

**Settings → Tailscale**, pick a name for the server, and choose how it signs in:

- **With a link.** Press **Connect**, open the link and sign in. The quickest way to try it. A service that is [a device of its own](#a-device-of-its-own) needs the same once, and Tailscale asks again after about six months unless you turn off key expiry for the device under **Machines** in its admin console.
- **With a key**, best for keeps. Everything joins by itself and never signs in again:
  1. In Tailscale's **access controls**, add the tag: `"tagOwners": {"tag:boatyard": ["autogroup:admin"]}`.
  2. Under **Settings → Trust credentials**, make an OAuth client with only **Auth Keys: write** and that tag.
  3. Paste its secret in Boatyard. It is stored encrypted and never shown again.

  A plain auth key works too, but expires within 90 days, and private services added after that can't join.

From a terminal: `boatyard tailscale on`, and `boatyard tailscale key` for a key.

## Back up to a NAS

With the server connected, a device there works by its name: add a [storage location](/docs/backups/#storage-locations) with the NAS's Tailscale name as the SFTP host, or in the S3 endpoint, such as `http://nas:9000`. Plain `http://` is fine here, because Tailscale encrypts the way.

A mounted folder (SMB, NFS) can't go over it: the mount belongs to the server's system, not to Boatyard.

## The panel, only from your devices

Tick **Open this panel there too**. It answers at the server's name on your network, and you still sign in. To close its public address, first check that the private one opens, then remove the panel's domain under **Settings → Domains**.

## Your own domains, only from your devices

Any domain of yours can lead to a service that only your own devices open, such as `wiki.example.com`. This needs Boatyard 2.6 or newer.

On the service's **Domains** page, under **Tailscale**, press **Add domain**, or press **Open on Tailscale only** at a domain it already has. **Make it private only** moves all of its domains and closes its published ports. Save and deploy. From a terminal: `boatyard domains add acme.production.wiki wiki.example.com --tailscale`.

The domain points at this server's own Tailscale address, and Boatyard passes visits on to the service. There is no device to sign in per service.

- **DNS:** with the domain's zone connected under [Settings → Network](/docs/domains/), Boatyard makes the record. If the name points elsewhere today, press **Take over**.
- **HTTPS:** Boatyard gets a Let's Encrypt certificate through the same Cloudflare connection, and renews it. Nothing has to reach the server from the internet for that.
- **Without Cloudflare:** point the domain at the server's `100.x` address yourself. It then opens over `http://`, which Tailscale encrypts on the way.

### A domain for another device

A domain can also lead to a NAS or any other device on your network. **Settings → Tailscale → Domain for a device** takes the domain, the device's name or its `100.x` address, and the port. Tick the box if the device itself answers over `https://`. From a terminal: `boatyard tailscale domain add nas.example.com nas:5000`.

### What to know first

- The name isn't a secret. Anyone can look up that it points at a `100.x` address, and names with a certificate appear in public certificate logs. Only your devices can open it.
- All these domains share the server's one address. Tailscale's rules can let someone reach all of them or none. For rules per service, use a device of its own, below.
- The same goes for a domain that leads to a device: whoever may reach this server opens it, even if your rules keep them from the device itself.
- A few home routers and DNS filters refuse public names that point at private addresses (DNS rebinding protection). Allow the domain there if it doesn't open on one network only.
- A domain is either public or on Tailscale only, never both. Previews and copies of an environment don't get these domains.

## A device of its own

Under **Tailscale** on a service's **Domains** page, tick **A device of its own** when a service needs Tailscale rules of its own. For a database this is called **Private address**, and it is the only way, because databases don't use domains. It becomes `<service>-<environment>-<project>` on your network, or the name you choose, and signs in once like any device. Websites open in the browser; a database answers on its own port, with the same login.

These addresses open over `https://` when **HTTPS certificates** are on under **DNS** in Tailscale's admin console, and over `http://` until then.

## Let an app use a device

Under **Devices it may connect to**, name the device and the port, such as `nas` and `9000`. The app then connects to `nas:9000`. Boatyard opens no other device or port for it, and nothing for services without such a list.

That holds for the way through Boatyard. If the server itself, or the computer or router it sits behind, is on Tailscale too, apps may reach your devices that way as well, as they could before. A rented server on its own doesn't have such a way.

This works on every server of yours, and only over TCP: no UDP, and no SMB or NFS mounts.

`boatyard.json` can't hold these settings: whoever can push to the repository would get at your devices. In an environment that follows such a file, you can still change them in the panel. Previews never get them.

## Keep a hacked server out of your home

Tailscale lets every device reach every other one until you say otherwise. Boatyard only opens what you name, but someone who takes over the whole server gets around Boatyard. Tailscale's own rules stop them there.

**Settings → Tailscale** writes those rules for you, from the locations and devices you use: your devices reach everything, Boatyard reaches the NAS on the ports it needs, and nothing else. Paste them in Tailscale's **access controls**. Two things to know:

- Rules only add up. The default rule that allows everything has to go, or the others mean nothing. If you have rules of your own, merge them.
- They apply to the tag. A server that signed in with a link counts as you: give it the tag under **Machines**, or join with an OAuth client.

Look again after you add a location or a device: it needs a rule too.

## Turn off, disconnect, restore

- **Turn off** keeps the sign-in, and **Connect** brings everything back.
- **Disconnect** signs all of it out and forgets the key.
- Tailscale keeps listing devices that signed out, or whose service is gone, as expired. Remove them under **Machines**; while the old one is there, a new one with the same name gets a number (`wiki-1`).
- Backups of Boatyard hold the settings and the key, not the sign-in. After a restore on a new server, devices join again by themselves with an OAuth client, or show their links again.

## Good to know

- Requests to private addresses are not counted in [traffic](/docs/observability/).
- Domain protection (passwords, allowed addresses) belongs to domains. Private addresses and domains on Tailscale are open to every device your Tailscale rules let in.
- A shared database has no private address; a dedicated one can.
- Each service that is a device of its own adds one to your Tailscale plan and takes some memory on the server.
