# Builds that print a lot

**Changed**

- A build that prints thousands of lines no longer fails although it finished.
  Boatyard saved its log one line at a time, which on a slow disk took longer
  than the build. When output was still waiting more than five seconds after the
  build's end, the deploy failed with "WaitDelay expired before I/O complete".
  Lines are now saved many at a time, so such deploys are also much faster.
- If a command ends well and the end of its output still can't be saved in time,
  the deploy goes on. At most the end of its log is missing.
