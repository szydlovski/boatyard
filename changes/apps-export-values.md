# Apps files: plain settings in an export

**New**
- `boatyard apps export … --values LOG_LEVEL,api.PORT` writes the values of the variables and build arguments you name into the file, so that it can set the app up again by itself. Everything else stays in Boatyard as before, and the export still names it. Build secrets and database passwords never go in.
- An assistant that runs the export doesn't see these values.

**Changed**
- An apps file with `<hidden>` as a value is refused. It only stands for a value an assistant isn't shown.
