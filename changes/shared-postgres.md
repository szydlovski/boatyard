# Shared Postgres

**Changed**

- The shared Postgres server now has the light health check that dedicated
  databases got in 2.0: every 30 seconds instead of every 2. A shared server
  made by an older version kept the old check, which cost about 2% of a CPU
  around the clock. The new one takes about 0.25%.
- **The shared Postgres server restarts once, in the night after the update.**
  Docker can't change the check of a running container, so Passify replaces
  the container. Every shared database is away for a few seconds and open
  connections are closed. Apps that reconnect by themselves need nothing; one
  that doesn't has to be restarted.
- It happens in the hour set for automatic updates, also when those are off:
  4:00 on the server's clock unless you changed it. It waits while a deploy,
  backup or restore drill runs. To have it at another time, change the hour
  under Updates → Automatic updates. Settings → Servers & updates says when a restart is
  due, and Activity shows it afterwards.
- Data, passwords, addresses and networks stay. If the new container doesn't
  start, the old one runs again, Passify tells you, and it isn't tried again
  until the next version.
- Dedicated databases aren't affected. They get the light check with their
  next deploy.

**To do by hand**

- Nothing.

**Decisions**

- Deploying a shared database doesn't replace the server, because that would
  cut off all the others at a moment nobody chose.
- When the shared server is down anyway, its next start uses a new container
  right away.

**Not tested**

- The CPU use on a real server. The figures are from a test machine, with an
  idle Postgres and each check.
- A replacement with services on other servers connected to it.
