#!/usr/bin/env bash
# Rebuilds the vendored Monaco editor used by the console code view
# (core/pkg/server/console/vendor/monaco). Vendored so the console works
# offline and air-gapped with no CDN. Pinned versions; only the editor core,
# the diff editor and the languages infrastructure repos use (Terraform/HCL,
# YAML, Markdown, shell, Go, Python, Dockerfile, INI, JS/TS, SQL, XML).
set -euo pipefail
MONACO=0.58.0
ESBUILD=0.25.9
root=$(cd "$(dirname "$0")/.." && pwd)
out="$root/core/pkg/server/console/vendor/monaco"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
npm init -y >/dev/null
npm install --silent --no-audit --no-fund "monaco-editor@$MONACO" "esbuild@$ESBUILD"
M=node_modules/monaco-editor/esm/vs/editor
{
  echo "import * as monaco from './$M/editor.api.js';"
  grep -E "^import '\./(contrib|browser|standalone|common)/|^import '\.\./(base|features)/" "$M/editor.main.js" |
    sed "s#'\./#'./$M/#; s#'\.\./#'./$M/../#"
  for l in hcl yaml markdown shell go python dockerfile ini javascript typescript sql xml; do
    echo "import './$M/../languages/definitions/$l/register.js';"
  done
  echo "self.MonacoEnvironment = { getWorker: () => new Worker('/console/vendor/monaco/editor.worker.js') };"
  echo "window.monaco = monaco;"
} > entry.js
rm -rf "$out" && mkdir -p "$out"
npx esbuild entry.js --bundle --minify --format=iife --loader:.ttf=file --outdir="$out" \
  --entry-names=monaco --asset-names='[name]' --legal-comments=none --log-level=warning
npx esbuild "$M/editor.worker.js" --bundle --minify --format=iife --outfile="$out/editor.worker.js" \
  --legal-comments=none --log-level=warning
cp node_modules/monaco-editor/LICENSE "$out/LICENSE"
echo "monaco-editor $MONACO (MIT), built with esbuild $ESBUILD by scripts/build-monaco.sh" > "$out/VERSION"
ls -la "$out"
