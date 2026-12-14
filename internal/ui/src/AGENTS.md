# internal/ui/src

Source for the public website CSS only. `styles.css` imports the shared
Plauder.Party Tailwind theme, Poppins fonts and local Font Awesome subset.
`assets/css/site.css` is generated and committed.

- Keep colors/typography aligned with the main website.
- No external CDN URLs.
- Run `make ui-css` after changing templates, plugin page classes or these
  sources. Do not hand-edit the minified output.
- The output is served at `/assets/css/site.css`; font URLs are root-relative.
