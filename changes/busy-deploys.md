# Deploys, saves and settings files

**Fixed**

- A push, or an applied `boatyard.json`, that arrives while its service is busy
  is now deployed when the service is free, also after a restart of Boatyard.
  Several of them make one deploy of the newest version. Before, it was skipped
  or stayed "Changes not deployed".
- **Save & deploy** of a domain also deploys what was saved before and never
  deployed. Before, that was shown as deployed though it didn't run.
- A push whose `boatyard.json` couldn't be read or applied can be sent again with
  GitHub's **Redeliver**.
- `boatyard up` and `boatyard stack apply` say when a deploy waits for something
  else, and stop after two minutes in which nothing runs, not after an hour.
- An edit saved while `boatyard.json` was being applied, or a shared variable
  saved during a copy of variables, is no longer overwritten. Shared variables
  saved at the same moment no longer fail with an internal error.
- `boatyard.json` is checked as a whole: two services on one address or public
  port are refused, one commit can hand an address from one service to another,
  and ports left to Boatyard differ.
- A misspelled setting inside a service in `boatyard.json` is refused and named,
  as the API does. Before, it was left out in silence.
- An exported `boatyard.json` with a host-access compose stack can be applied
  again: host access stays in Boatyard and is listed under the notes.
- Pull requests closed while their preview is set up lose it, a push during the
  removal of an expired preview gets a new one, and a preview put to sleep while
  it wakes shows as asleep.
- Refused requests leave nothing behind: a service that can't be created no
  longer declares its inputs, and a deploy refused after saving says that the
  settings are saved.
- Assistants see response headers as they are, and a hidden value that has
  nothing behind it is refused, not saved as `<hidden>`.

**Changed**

- `boatyard db upgrade` and `boatyard db forget` need `--yes`. Scripts that use
  them have to add it.
- An environment that follows a repository's `boatyard.json` refuses any other
  file (`boatyard up`, or a file sent to the API), as it refuses edits. Stop
  following the repository first.

**To do by hand**

- If a push fails with "unknown field" after the update, correct the named
  setting in `boatyard.json`: it had no effect before.
