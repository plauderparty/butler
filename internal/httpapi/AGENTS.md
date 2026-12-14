# internal/httpapi

Operational JSON API. `/healthz` is minimal and public. Detailed health,
status, permission simulation and invite decisions require superuser auth.
Do not put public website handlers here; they live in `internal/ui`.

Keep errors generic in public responses; never include tokens, device IDs or
private room data in unauthenticated payloads.
