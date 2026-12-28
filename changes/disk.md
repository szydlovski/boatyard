# Disk space: a cleanup that keeps up, and what fills the disk

**New**
- **What fills the disk** on each server's page: volumes, images, build cache, containers and logs, Passify's own files. Open a line for the biggest items and the services they belong to.
- `passify disk [server]` prints it and `passify disk clean` cleans up now. For agents: `servers.disk`.

**Changed**
- The daily cleanup holds the build cache to a tenth of the disk (2 to 20 GB), the longest unused going first. Before, it only removed what was unused for a week, so frequent deploys could fill the disk.
- It also removes old images that Passify downloaded. The one that runs and the two before it stay, and so does any image that Passify didn't bring or that its registry no longer has.
- "Freed" is measured before and after. It used to add up whole images, counting layers they share many times over.
- Disk use leaves out what the file system reserves for root, like the percentage `df` shows. A disk looks a little less full than before, also to the disk space alert.
- `services.volumes` returns the last measured size without being asked to measure, and sizes of volumes on other servers are their own.

**To do by hand:** nothing. The first cleanup runs 15 minutes after the update and may free a lot; the next build of each app can be slower once.

**Decisions**
- Images that compose stacks ran before this version and no longer use aren't known to be Passify's, so they stay. The page lists them as unused.
- Old images of deleted services stay for the same reason, if they were downloaded before this version.

**Not tested**
- Private registries that need a login, when the cleanup asks whether they still have an image. If the answer is no, the image stays.
