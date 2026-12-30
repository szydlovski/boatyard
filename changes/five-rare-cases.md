# Fewer ways to lose data

**Fixed**
- A backup made while the same service was being restored could hold half of its data and still count as good. The two now wait for each other; other services' backups go on.
- Two storage locations with the same bucket and folder deleted each other's copies. Passify refuses the second one. Where two already exist, a copy stays until the rules of both are done with it.
- Two compose stacks whose project, environment and name join into the same text (`shop` / `eu-production` and `shop-eu` / `production`) shared containers and volumes, so deleting one with its data deleted the other's. Passify refuses to create or deploy the second one, and deleting one of an existing pair leaves the volumes in place.
- Start, Restart and Deploy of a compose stack first remove the unfinished containers that a failed deploy of an older version left. Before, two databases could run on the same data.
- Tailscale with an OAuth client: when Tailscale's API took requests but never answered, deploys and a restart of Passify could hang. It now gives up after a minute and tries again later.

**Not tested**
- The key Passify now makes itself with an OAuth client was tried against a stand-in for Tailscale's API, not the real one.
