# deploy/

Deployment examples are not the source of secrets. Keep the dashboard bound to
loopback or TLS+auth, keep one replica per data volume, and preserve the
`/healthz` Docker healthcheck. Public website routes are safe to expose; the
PocketBase dashboard is not.
