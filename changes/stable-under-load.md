# A server that stays up under heavy work

**New**

- Heavy work takes turns. Builds, restores, moves, database upgrades and backups
  run one at a time, or two at a time on servers from 8 CPUs and 15 GB. What
  waits says so in its log. Before, any number of them ran at once.
- Builds get the memory that your apps leave free, less a small reserve, and
  never more than 60% of the server's. They get only the CPU time that nothing
  else wants. A build that needs more fails and says so. Before, Linux ended
  whatever it liked, such as the proxy or a database.
- SSH, Docker, the proxy and Boatyard always keep some CPU and memory, so that
  you can sign in and use the panel however busy the server is. The same goes
  for connected servers.
- **Stop** ends a restore drill at once: on the Backups page, with
  `boatyard drill stop`, or `backups.drills.stop` over MCP.

**Changed**

- A restore drill can't slow the server down any more. It gets a sliver of the
  CPU and at most a quarter of the memory, and stands still while other heavy
  work runs or your apps are short of memory. It may take longer.
- A file that needs more memory than a drill may use is skipped, with the
  reason, and doesn't fail the drill.
- A drill ends when its container ends. Before, it could hang for good.
- A drill that a restart cut off is shown as **Stopped**, not as running for
  ever, also those of earlier versions. Boatyard ends the drill when it stops
  itself, so nothing of it stays behind.

**To do by hand:** nothing. The first build of each app after the update builds
everything once more. A build that only just fitted into memory may now fail with
a message that says so; a memory limit on your largest app makes room.

**Decisions**

- `BOATYARD_HEAVY_JOBS` and `BOATYARD_BUILD_MEMORY_MB` in
  `/etc/boatyard/boatyard.env` change the limits.
- A scheduled backup waits up to 30 minutes for its turn, then runs anyway.
- A stopped drill doesn't hold up automatic updates.
- The limits need systemd or cgroup v2. Elsewhere heavy work still takes turns,
  and drills keep their limits.

**Not tested**

- Real servers under real load: tried on a small virtual machine only.
- Builds of compose stacks on connected servers have no memory limit.
