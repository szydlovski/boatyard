# Passify is now Boatyard

**New**

- Passify is called Boatyard: the panel, the `boatyard` command, the docs, the website, emails and Boatyard Bridge. An instance you named yourself keeps its name.

**Changed**

- The stack file is `boatyard.json`. `passify.json` goes on working, and an environment that follows it finds the file when you rename it.
- Settings and CI variables start with `BOATYARD_`. The `PASSIFY_` ones go on working.
- A server that was set up as Passify keeps its paths and its service name (`/opt/passify`, `passify.service`). New servers use `/opt/boatyard` and `boatyard.service`.

**To do by hand**

- Nothing for the update itself. When you like: install the new `boatyard` command, and rename your GitHub App on GitHub and the connector in your AI assistant.

**Decisions**

- Names that nobody types and that running services depend on keep the old spelling everywhere: container labels, volumes, networks, `passify-caddy`, DNS and backup markers, cookies and `X-Passify-` headers.
- The server program is `boatyard-server`, not `boatyardd`.
- Every release also carries its programs under the old names, so that servers and CI jobs from before can fetch them.
