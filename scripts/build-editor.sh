#!/usr/bin/env bash
# Rebuild web/vendor/codemirror.bundle.js from editor/ (entry.js, its local
# modules and the pinned package-lock.json). Installs into a throwaway
# directory so no node_modules ever lands under web/ (which is go:embed'ed).
#   scripts/build-editor.sh           # npm ci from the lockfile
#   scripts/build-editor.sh --update  # npm install, refreshing the lockfile
set -euo pipefail
repo=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/acp-editor-build.XXXXXX")
trap 'rm -rf "$work"' EXIT
cp "$repo/editor/package.json" "$repo"/editor/*.js "$work/"
[ -f "$repo/editor/package-lock.json" ] && cp "$repo/editor/package-lock.json" "$work/"
cd "$work"
if [ "${1:-}" = --update ] || [ ! -f package-lock.json ]; then
  nix shell nixpkgs#nodejs -c npm install --no-audit --no-fund
  cp package-lock.json "$repo/editor/package-lock.json"
else
  nix shell nixpkgs#nodejs -c npm ci --no-audit --no-fund
fi
nix shell nixpkgs#esbuild -c esbuild entry.js --bundle --minify --format=iife \
  --target=es2020 --legal-comments=none --outfile="$repo/web/vendor/codemirror.bundle.js"
ls -l "$repo/web/vendor/codemirror.bundle.js"
