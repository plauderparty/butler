#!/usr/bin/env bash
# Build the public website's minified CSS from the shared Plauder.Party styles.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
NODE_DIR="$ROOT/.cache/ui-node"
SRC="$ROOT/internal/ui/src/styles.css"
OUT="$ROOT/internal/ui/assets/css/site.css"

command -v npm >/dev/null 2>&1 || { echo "npm is required to build the UI CSS" >&2; exit 1; }
mkdir -p "$NODE_DIR" "$(dirname "$OUT")"
if [ ! -x "$NODE_DIR/node_modules/.bin/tailwindcss" ]; then
  (cd "$NODE_DIR" && npm init -y >/dev/null 2>&1 && npm install --no-audit --no-fund \
    "@tailwindcss/cli@${TAILWIND_VERSION:-4.3.3}" \
    "@tailwindcss/typography@${TAILWIND_TYPOGRAPHY_VERSION:-0.5.20}" \
    "tailwindcss@${TAILWIND_VERSION:-4.3.3}" >/dev/null)
fi

ln -sfn "$NODE_DIR/node_modules" "$ROOT/internal/ui/src/node_modules"
trap 'rm -f "$ROOT/internal/ui/src/node_modules"' EXIT
"$NODE_DIR/node_modules/.bin/tailwindcss" -i "$SRC" -o "$OUT" --minify
