# scripts/

Operational scripts must be safe to run repeatedly, quote paths, and never
print secrets. Release scripts follow `YYYY.MM.N`, classify state before
mutating it, never overwrite published artifacts, and must not delete the
current release tag. Retention is four complete releases across releases,
tags and images. The UI CSS build is separate from the Go build.

`dev.sh` owns the foreground lifecycle of `make dev`: it follows every active
service's logs, turns the first signal into a graceful stop, and escalates to
`docker kill` on a second signal or `DEV_STOP_TIMEOUT`. It may only stop
containers in the Compose project that carry the dev label. Poll background
jobs from the main loop instead of blocking on a foreground Docker command so
signals can always trigger cleanup and escalation.
