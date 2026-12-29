# Restarting what is stopped

**Fixed**
- **Restart** on a stopped app, database or site starts it. Before, it said it succeeded and the app ran, but its site kept answering 503 "This service is stopped" until you pressed Start.
- Pages with a Tailscale-only domain that has no certificate yet no longer wait up to 20 seconds when Cloudflare doesn't answer.
