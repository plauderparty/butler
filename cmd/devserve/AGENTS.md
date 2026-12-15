# cmd/devserve

Development-only process supervisor used by `make dev`; it is not part of the
production image.

- `watch.go` fingerprints only files that can affect the root package build.
  Runtime data, tests, docs, tooling and deployment files must stay ignored so
  they do not trigger restarts.
- Builds delegate to `scripts/build.sh`, the same compiler definition used by
  the production image. Builds run in their own process group and write to a
  temporary file. Never overwrite the running binary before a build succeeds.
  A failed build must leave the previous application running.
- The application runs as a child in its own process group. Reloads use SIGTERM
  followed by SIGKILL after `DEV_RELOAD_TIMEOUT`. Container shutdown forwards
  SIGTERM and lets Docker enforce the stop grace period; the host script owns
  the forced-kill timeout, and a second signal to the supervisor kills
  immediately.
- The supervisor must never require a writable source tree. Build output and
  caches belong in the configured build/cache directories.

Tests use a fake builder and small shell application to cover successful
reloads, failed builds, forced shutdown and second-signal escalation.
