---
title: Several apps from one file
description: Describe the apps of a server in one file, preview the changes, and apply them in one go.
---

An apps file describes several apps of one Boatyard server. `boatyard plan` shows what it would change, `boatyard apply` does it. Keep the file in a repository, usually a private one, with one file per server:

```json title="boatyard/main-server.json"
{
  "id": "main-server",
  "panel": "boatyard.example.com",
  "apps": {
    "shop": {
      "project": "acme",
      "inputs": {
        "STRIPE_KEY": "Stripe dashboard → Developers → API keys",
        "SESSION_KEY": { "generate": true }
      },
      "services": {
        "db": { "database": { "engine": "postgres", "shared": true }, "backups": { "hour": 3 } },
        "files": { "bucket": { "shared": true } },
        "api": {
          "image": "ghcr.io/acme/shop:1.0", "imageTag": "deploy",
          "env": { "DATABASE_URL": "${{db.url}}", "STRIPE_KEY": "${{env.STRIPE_KEY}}", "SESSION_KEY": "${{env.SESSION_KEY}}" },
          "domains": [{ "host": "shop.example.com", "port": 8080 }]
        }
      }
    },
    "blog": {
      "project": "acme",
      "services": {
        "blog": { "git": { "repo": "acme/blog", "branch": "main" }, "domains": [{ "host": "blog.example.com", "port": 3000 }] }
      }
    }
  }
}
```

- **An app is a named group of services** in one environment of a project (`environment`, `production` unless you say otherwise). A project can hold several apps, and services that no file names.
- **`id` and the apps' names stay the same for good.** Boatyard keeps under them which services belong to the file, so there is no state file to look after. You can move the file anywhere.
- **`panel`** is the one server the file is for. Another server refuses it.
- **Everything the file doesn't name is left alone.**

Services are written as in a [stack file](/docs/stack-file/), with the whole [spec](/docs/spec/). Secrets don't go in: name them under `inputs` and reference `${{env.NAME}}`.

An apps file is not a `boatyard.json`. That one lies in an app's own repository and manages a whole environment. An environment that follows one can't also hold services of an apps file.

## Besides the spec

| Key | What it does |
|---|---|
| `backups` | `{ "hour": 3 }` backs up everything the service has every day at that hour, `false` says it needs none. Left out, you choose backups in the panel |
| `imageTag` | `"deploy"`: deploys from CI choose the image's tag, and the file only says where a new service starts |
| `source` | `"upload"`: the code is a folder sent with `boatyard deploy --dir` |
| `renamedFrom` | the service's name before, so that it keeps its data. `""` says that it is new |

## Preview and apply

```sh
boatyard plan boatyard/main-server.json
boatyard apply boatyard/main-server.json
```

`plan` changes nothing. It lists each service with its changes, what restarts, inputs that still need a value, and a number. `apply` shows the same preview and asks first. Then it saves everything together, or nothing, and deploys what changed, databases first.

`apply --preview 12` applies a preview you saw before, without asking again. If the file or the server changed since then, so that something else would happen, Boatyard refuses and you look at a new preview.

- A service whose input has no value waits: fill it in on the project's **Variables** tab and deploy it.
- When a deploy fails, the version before keeps running. Apply the file again to try once more.
- `boatyard apps` lists what the files manage, and `boatyard apps history` who applied what and when.

Both commands use the sign-in for the server in `panel`. Sign in once with `boatyard login`.

## Start from what runs

```sh
boatyard apps export main-server shop=acme.production.api,acme.production.db blog=acme.production.blog -o boatyard/main-server.json
boatyard plan boatyard/main-server.json --adopt shop,blog
boatyard apply boatyard/main-server.json --adopt shop,blog
```

The export holds no secrets. A variable that is one reference, such as `${{db.url}}`, goes in. It names what stays in Boatyard, such as variables with a value or with text around a reference: write into the file the ones that are no secret, or leave them where they are.

To have the plain settings written for you, name them. The file then has all it needs to set the app up again elsewhere:

```sh
boatyard apps export main-server shop=acme --values LOG_LEVEL,api.PORT -o boatyard/main-server.json
```

`LOG_LEVEL` counts for every service in the export, `api.PORT` only for `api`. Name only what anyone who reads the repository may know. Build secrets and passwords of databases never go in, and an assistant that runs the export sees `<hidden>` instead of the values.

A file never takes over running services by itself: `--adopt` names the apps that may. Nothing restarts when their settings stay the same.

## While a file manages a service

Its settings change in the file only. The panel, the [CLI](/docs/cli/) and [assistants](/docs/mcp/) refuse to edit, rename or delete it, and say which file and app it belongs to.

These still work by hand: deploys, restarts, rollbacks, images from CI (with `imageTag`), the project's variables, and what the file can't say, such as variables it doesn't name, secret files, build secrets, folders of the server and [Tailscale](/docs/tailscale/).

- **Take a service or an app out of the file** and it keeps running with its data. You can change or delete it by hand again. Nothing is ever deleted by an apply.
- **Take a setting out of the file** and it goes back to its default. Variables go too, if the file had set them.
- **Move a service to another app** of the same environment by moving it in the file.

## Previews in CI

A pull request can show what it would change. Make a key that can only preview this one file, for the projects it has apps in:

```sh
boatyard tokens create-preview "GitHub Actions" main-server acme
```

Save it as the secret `BOATYARD_TOKEN`, then:

```yaml title=".github/workflows/boatyard.yml"
on:
  pull_request:
    paths: [boatyard/**]
permissions:
  contents: read
  pull-requests: write
jobs:
  preview:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
      - uses: szydlovski/boatyard-actions/plan@v1
        with:
          server: https://boatyard.example.com
          file: boatyard/main-server.json
          token: ${{ secrets.BOATYARD_TOKEN }}
```

The step writes the preview into one comment on the pull request and fails when the file can't be applied. After the merge, apply it from your computer.

A preview key can't change anything or read values. It does see the names and settings of services in the projects it is for, so treat it as a secret.
