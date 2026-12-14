# internal/ui

Public, read-only website. No login, no write endpoints, no CSRF surface.

## Rules

- Never render private rooms, private member lists, device IDs, fingerprints,
  auth errors or outbox data.
- Use the public `directory.Service` for spaces and rooms.
- Plugin pages are public by contract and get only `ui.PageContext` with the
  public directory, bot status and request. Do not add admin forms.
- All pages are server-rendered with `html/template`; escape data.
- Keep the in-memory page cache (default 10s). Directory changes call
  `Server.Invalidate`.
- CSS source is `src/styles.css`; `assets/css/site.css` is minified and
  committed. Rebuild with `make ui-css` when classes/templates change.
- Do not add external CDNs. Fonts and icons are local.

## Routes

`/` status + communities, `/c/{slug}`, `/r/{slug}`,
`/plugins/{plugin}[/{page}]`, `/assets/*`, `/robots.txt`.
