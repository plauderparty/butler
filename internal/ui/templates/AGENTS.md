# internal/ui/templates

Go `html/template` fragments for the public site. `base.html` wraps page
templates (`home`, `community`, `room`, `plugin`, `notfound`).

- Escape all data; never build HTML from user input without `html/template`.
- Use only public directory/status data.
- Keep the shared website visual language (`internal/ui/src/styles.css`).
- If you add a Tailwind utility, run `make ui-css` and commit the minified
  `assets/css/site.css`.
