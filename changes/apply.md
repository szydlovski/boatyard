# Several apps from one file

**New**

- Describe several apps of a server in one file and apply it in one go:
  `boatyard plan <file>` shows what would change, `boatyard apply <file>` asks
  and does it. An app is a named group of services in a project, so one project
  can hold several.
- The file can manage only some of your services. The rest stays as it is, and
  is still changed by hand.
- Start from what runs: `boatyard apps export` writes the file, and `--adopt`
  hands the services over. Nothing restarts when their settings stay the same.
- It covers apps, databases, buckets (also shared ones), domains, cron jobs,
  daily backups and the inputs a person fills in. Deploys from CI can keep
  choosing an image's tag.
- For pull requests: a preview key that can only preview one file
  (`boatyard tokens create-preview`).
- `boatyard apps` shows what the files manage, and `boatyard apps history` who
  applied what.

**Changed**

- Settings of a service that an apps file manages are read-only in the panel,
  which names the file. Services without a file work as before.
- Inputs in a `boatyard.json` can generate key pairs too.
- The assistants' overview no longer says that an environment is locked by its
  file when that file was applied by hand.

**Fixed**

- The first shared bucket on a server could fail to deploy when another service
  started at the same moment.

**Decisions**

- A service taken out of the file keeps running and is changed by hand again. An
  apply never deletes anything.
- Applying needs full access, so it runs from your computer. CI only previews.
- An apply that would do something else than its preview showed is refused.

**Not tested**

- Files with hundreds of services.
