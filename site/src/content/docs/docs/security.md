---
title: Sign-in and security
description: The API token, OpenID Connect sign-in, sessions, and how Boatyard keeps the panel off the open internet.
---

## The API token

There's one secret: the API token in `data/api-token`. Keep it in your password manager. It signs in to the panel and authenticates the API and the CLI in CI. Rotating it (replace the file and restart) signs everyone out and ends every assistant's access.

## OpenID Connect

**Settings → Access** adds sign-in through any OpenID Connect provider. Boatyard runs the authorization code flow with PKCE as a confidential client. Pick the groups that may use the panel, or explicitly allow anyone the provider lets in.

## Read-only access

Every sign-in has a role: full access, or read-only. Read-only sign-ins see everything except secret values (they show as `<hidden>`; a plain reference such as `${{db.url}}` is shown) and can't change anything: deploys, edits, deletes, restarts, terminals, backup keys and downloads are refused with `403 read_only`. The check is in the API, so the panel, the CLI and the MCP all follow it.

You get read-only access by:

- **Read-only token.** Settings → Access → Read-only token makes a second token (`pfv_…`). Paste it on the sign-in screen, use it with `boatyard login <server> --token`, or as a Bearer for an agent. Replacing or turning it off signs out everyone who used it.
- **Read-only groups.** In the OpenID Connect settings, members of a read-only group sign in read-only. Someone in both an admin and a read-only group gets full access.
- **Read-only apps.** The consent page has a "Read-only" box (`boatyard login --read-only` ticks it). Anyone signed in read-only can only connect read-only apps.

## Deploy tokens

A deploy token (`pfd_…`) lets CI deploy the services you pick and follow those deploys. It can't read settings, variables or running services' logs, change anything else, or sign in to the panel or the MCP. For an image service it may choose the tag or digest, not a different image. Make one under **Settings → Access → Deploy tokens** or with `boatyard tokens create`; it's shown once, and removing it stops it at once.

In GitHub Actions, after the job that pushes the image:

```yaml
- uses: szydlovski/boatyard-actions@v1
  with:
    server: https://boatyard.example.com
    token: ${{ secrets.BOATYARD_TOKEN }}
    service: acme.production.api
    image: ghcr.io/acme/api:sha-${{ github.sha }}
```

The step follows the deploy and fails when it fails. An image that can't be pulled always fails it, even when the server has an older copy. [The action's page](https://github.com/szydlovski/boatyard-actions) lists its other settings.

## Preview keys

A preview key (`pfp_…`) lets CI preview one [apps file](/docs/apps-file/) for the projects you name. It changes nothing and never gets a variable's value. Make one with `boatyard tokens create-preview`; it's shown once. Remove it under **Settings → Access → Deploy tokens** or with `boatyard tokens remove`.

## Sessions

Sessions are stored server-side. **Settings → Access → Signed-in browsers** signs out one browser, the others, or everyone. Sign-in attempts back off per real client address, so someone else's wrong tokens don't lock you out.

## Network exposure

- The panel listens on loopback by default. Reach it over an SSH tunnel or through the HTTPS panel domain.
- Only loopback, Boatyard's own Caddy and cloudflared containers, and `BOATYARD_TRUSTED_PROXIES` may set `X-Forwarded-For` or `X-Forwarded-Proto`. From anyone else those headers are ignored.
- Databases aren't published unless you add a [TCP port](/docs/services/tcp-ports/).

## Secrets at rest

Variables, build secrets and passwords are sealed with AES-GCM under `data/master.key`. Backups are encrypted with a separate `data/backup.key` that is never inside them.

## Assistants

Apps connected through [MCP](/docs/mcp/) act with your access but never see secret values. **Settings → Access** lists them and disconnects them.
