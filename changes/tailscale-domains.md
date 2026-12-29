# Your own domains on Tailscale

**New**

- Point any domain of yours at a service that only your own devices open: on
  its Domains page, under Tailscale. It gets a DNS record and an HTTPS
  certificate through your Cloudflare connection, and there is no new device
  to sign in to Tailscale.
- **Open on Tailscale only** at a public domain moves it there.
- A domain can also lead to another device on your network, such as a NAS:
  Settings → Tailscale → Domain for a device.
- `passify domains add <service> <domain> --tailscale` and
  `passify tailscale domain add <domain> <device:port>`; assistants can do it
  too.

**Changed**

- This is now the first choice for a private service. The address that signs
  in as a device of its own is called **A device of its own**; existing ones
  keep working as they are.
- **Make it private only** keeps a service's domains and opens them on
  Tailscale only. It used to remove them.
- A dedicated bucket's public files now also open at its private address.

**To do by hand**

- Nothing. Before going back to an older version, note that it doesn't know
  these domains: they stop answering until you update again.

**Decisions**

- All these domains share the server's one Tailscale address, so Tailscale's
  rules can't tell them apart. A device of its own still can.
- They can't be set in `passify.json`, and previews and copies don't get them.

**Not tested**

- A domain for another device, on a real Tailscale network. Tests use a
  stand-in. Domains for services were tried on a real network, with real
  Cloudflare DNS and Let's Encrypt.
