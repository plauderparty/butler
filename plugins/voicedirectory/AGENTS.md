# plugins/voicedirectory

Reference plugin. It registers only a public page and reads only
`ui.PageContext.Directory`. Keep it a minimal demonstration:

- Never add private data, admin actions or direct database access.
- Filter `snap.Available` and `Listed` before rendering.
- Public page classes must be present in `internal/ui/src` when CSS changes.
- Manifest claims public call invites only; do not claim private rooms.
