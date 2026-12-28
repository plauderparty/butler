# internal/ui

Read-only public website driven only by the cached `publicsite.Snapshot`.
Never render private channel content, tokens, device IDs or member identifiers.
Keep the in-memory page cache and fail-closed invisibility when the snapshot is
unavailable or stale. CSS source is `src/styles.css`; rebuild with
`make ui-css` when classes/templates change.
