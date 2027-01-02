---
title: CLI
description: The boatyard command for deploys, logs, variables, scripts and the local loop.
---

`boatyard` signs in to a server once through the browser and keeps a token per server in your config directory. Release pages carry builds for Linux, macOS and Windows, or build it yourself:

```sh
go build -o boatyard ./cmd/boatyard
```

## Signing in

```sh
boatyard login https://boatyard.example.com
```

This opens the same OAuth consent page assistants use, with a one-off listener on `127.0.0.1` to catch the answer. The CLI's token opens the whole API, like the panel, and the consent page says so.

In CI, set `BOATYARD_SERVER` and `BOATYARD_TOKEN` (a [deploy token](/docs/security/#deploy-tokens), a [preview key](/docs/apps-file/#previews-in-ci), or the API token) instead of signing in. Add `--json` to any command for machine-readable output.

In GitHub Actions, `szydlovski/boatyard-actions@v1` [deploys a service](/docs/security/#deploy-tokens), and `szydlovski/boatyard-actions/setup@v1` installs `boatyard` for the steps after it.

## Everyday commands

```sh
boatyard status                      # the server's Boatyard version, services, what needs attention
boatyard version                     # the CLI's version and the server's
boatyard deploy acme.production.api  # follows the deploy log; --rebuild, --no-wait
boatyard deploy acme.production.api --image ghcr.io/acme/api:1.5   # another tag of its image
boatyard logs acme.production.api -f
boatyard vars acme                   # set or missing per environment, never values
boatyard vars set acme production MODE=live
boatyard vars generate acme production SESSION_KEY IMGPROXY_KEY=hex:64   # random, never shown
boatyard domains acme.production.web   # its domains and addresses
boatyard domains add acme.production.web www.acme.com   # --port, --path, --no-https
boatyard domains remove acme.production.web www.acme.com
boatyard traffic acme.production.web
boatyard jobs acme.production.api    # cron jobs; jobs run <service> <job>
boatyard drill run                   # a restore drill now
boatyard drill stop                  # end the one in progress
boatyard registries add ghcr.io --username you < token.txt   # a private registry's login
boatyard tokens create "GitHub Actions" acme.production.api   # a token that can only deploy this
boatyard machines                    # servers
boatyard disk                        # what fills the disk; disk <server>, disk clean
boatyard move acme.production.api eu-2             # --with-data takes its volumes along
boatyard uptime acme.production.web  # the last 30 days
boatyard domains password acme.production.web      # the visitors' password, read from the terminal
boatyard db upgrade acme.production.db 18 --yes          # also: db move, db old, db back
boatyard bridge                      # Boatyard Bridge: bridge join <code>, bridge alerts on|off, bridge leave
boatyard tailscale                   # your private network: tailscale on|off, key, domain, panel on|off, policy, leave
boatyard update --check              # what a newer Boatyard changes
boatyard update 1.6.4 --older        # go back; asks for --older because old versions ignore new settings
```

## Several apps from one file

```sh
boatyard plan boatyard/main-server.json            # what an apps file would change
boatyard apply boatyard/main-server.json           # shows it, asks, applies it; --preview <number>, --yes, --no-wait
boatyard apps                                      # what apps files manage here; apps history, apps show <number>
boatyard apps export main-server shop=acme -o boatyard/main-server.json   # from what runs; --values LOG_LEVEL,api.PORT adds plain settings
```

See [Several apps from one file](/docs/apps-file/).

## Anything in the API

```sh
boatyard op --list volumes                         # find operations in the catalog
boatyard op services.volumes id=acme.production.api
boatyard run copy-vars.js                          # a script: api.call(name, args, body)
boatyard api GET /api/v1/system                    # a raw request
```

## The local loop

From a project folder:

```sh
boatyard link acme --create          # this folder is acme.production (.boatyard/link.json)
boatyard up                          # upload the folder, apply its boatyard.json, follow the deploys
boatyard up --plan                   # what it would change
boatyard run -- npm run dev          # a local command with the service's variables
boatyard env pull                    # the same variables into .env
boatyard stack export -o boatyard.json
boatyard stack link acme/app --branch main
boatyard templates                   # then: boatyard new umami stats
```

`boatyard up --plan` uploads the folder too (the server plans from what it would build), then changes nothing. It and `boatyard stack plan` exit with an error when the file can't be applied, so a CI job can check it.

`boatyard up` needs no Git. It packs the folder (leaving out `.git`, `node_modules`, `.env` files and whatever `.gitignore`, `.dockerignore` or `.boatyardignore` name), uploads it, and builds on the server exactly as from a clone. A folder without `boatyard.json` deploys as one service: its Dockerfile (port from `EXPOSE`), a static site if it's only files, else Railpack.

`boatyard run` and `env pull` get values with references resolved. A database host is its name on the server's private network, so open a tunnel to reach it from your machine.
