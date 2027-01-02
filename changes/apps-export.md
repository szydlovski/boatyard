# Apps files: exporting through an assistant

**Changed**
- An assistant that exports an apps file gets one it can use: an app or service whose name contains "secret", "token" or "password" is no longer hidden whole.
- Assistants and read-only sign-ins see a variable that is one reference and nothing else, such as `${{db.url}}`. Every other value stays `<hidden>`, also one with text around a reference.
- **An exported file no longer holds variables with text around a reference.** A value like `postgres://app:password@${{db.host}}` went into apps files and stack files as it was, password included. It now stays in Boatyard and is named in the notes, as plain values are.

**To do by hand:** if you exported a file with 2.13.0 or older, look through its `env` and `build.args` for a password next to a reference before you share it.
