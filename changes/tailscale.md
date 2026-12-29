# Tailscale

## New

- **Passify can join your Tailscale network** (Settings → Tailscale, `passify tailscale`). Sign in with a link, or paste an OAuth client once. Nothing to install on the server. Off until you turn it on.
- **Backups straight to a NAS at home**: use its Tailscale name in a storage location. No public address, open port or machine in between.
- **The panel from your own devices only**, at the server's private name.
- **Private services**: a site, app, bucket, stack or database gets an address only your devices open (Domains → Tailscale). "Make it private only" takes its public addresses away.
- **Apps can use a device there**, such as files on the NAS, through Passify only the devices and ports you name.
- **Access rules written for you**: a hacked server then reaches the NAS on the ports it needs and nothing else.

## Changed

- Passify's program is bigger: 13 → 20 MB to download, 34 → 52 MB on disk.
- Going back to a version before 2.5 makes private addresses and device access stop working.

## To do by hand

Nothing. To use it, see the docs page Tailscale.

## Decisions

- Tailscale runs inside Passify, so the server itself doesn't join and other programs on it can't use the network.
- Each private service is a device of its own, so Tailscale's rules can treat each differently.
- `passify.json` and previews can't set it: whoever can push would reach your devices. In an environment that follows the file it stays editable in the panel.
- WireGuard between Passify servers stays as it is.

## Not tested

- A real Tailscale network: the tests use Tailscale's own stand-in for its servers. That leaves real certificates, the OAuth client, approval of new devices and slow relayed connections.
- A real NAS over it.
- Apps on a second server reaching a device, on two real servers.
