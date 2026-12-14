# deploy/ansible

Example deployment only. Keep secrets in the inventory/vault, not templates.
Preserve the public `/healthz` probe and the loopback dashboard default. Public
website traffic is safe to expose; the PocketBase dashboard is not.
