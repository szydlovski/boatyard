# Tailscale sign-in

### New

- **A warning when a Tailscale sign-in isn't saved** on the server's disk. Such a device works until the next restart or update, and then has to be signed in again. Boatyard now says so on the overview and in Settings → Tailscale, before that happens.
- **The log says when a device waits for someone to sign it in.**

### Not tested

- Why a sign-in was once not saved. It couldn't be repeated in tests, so this warns about it and doesn't prevent it.
