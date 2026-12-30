# Build cache cleanup

**Fixed**

- The build cache could take several times its limit (a tenth of the disk, 2 to 20 GB). Docker keeps its own unpacked copy of layers that images have too, and Boatyard didn't count or remove it. Now it does, on every server.
- When the cleanup removes an old image, it also removes the build cache that only this image had. Before, it stayed for days.
- What a cleanup would free, on a server's page and in `boatyard disk`, no longer includes old cache that newer builds still use, nor images that no registry has.

**To do by hand:** nothing. The first daily cleanup after the update brings the cache under its limit. The next build of an app may take longer once.

**Decisions**

- Docker doesn't say how big its own copy is, only both copies together. The limit counts both, so the cache may end up somewhat below it.
- Cache that an image on the server still has goes only when the cache is over its limit, not after a week.
