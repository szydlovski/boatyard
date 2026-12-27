# Every server is watched the same way

**New**
- Alerts for a full disk, high CPU or memory and containers that keep restarting now cover every server. Before, they covered only the main one. An alert about another server names it and links to its page.
- CPU and memory history of services on other servers, on their **Observe** tab and on the server's page. Before, both stayed empty.

**Changed**
- The alert for a server that goes offline is on by default. If you saved your alert settings in 2.0, Passify keeps what you saved.
- A server that was cut off sends the figures of the last hour when it is back. They fill in the charts and raise no late alerts.
- Two folders on the same disk raise one disk alert, not two.

**To do by hand:** if you have more than one server and saved the alert settings in 2.0, check that **Servers that go offline** is ticked in **Settings → Alerts**.

**Decisions**
- Alerts about the main server read as before, without its name.
- One set of limits for all servers.
- What a server has wrong is remembered until Passify restarts. Afterwards a disk that is still full is reported again, as before.
- A container that belongs to no service Passify knows raises no alert on another server.

**Not tested**
- Agents on real servers. Two servers in containers were tried.
- Discord, Telegram and email with these alerts: they take the same way as every other alert.

For development: `scripts/e2e-fleet/alerts.sh` fills the disk of a second server, keeps it busy, breaks a container there and cuts it off, and checks what Passify says about each.
