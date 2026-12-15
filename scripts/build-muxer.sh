#!/usr/bin/env bash
# Regenerate the optional client recording bundle. Normal builds need no npm.
set -euo pipefail
dest="$(cd "$(dirname "$0")/../web/assets/vendor" && pwd)"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
npm install --ignore-scripts --no-audit --no-fund mediabunny@1.66.7 esbuild@0.28.2
cat > exports.js <<'JS'
export { Output, Mp4OutputFormat, EncodedVideoPacketSource,
  EncodedAudioPacketSource, EncodedPacket, StreamTarget } from 'mediabunny';
JS
node_modules/.bin/esbuild exports.js --bundle --format=esm --minify \
  --banner:js='// Mediabunny 1.66.7 by Vanilagy, MPL-2.0. Source https://registry.npmjs.org/mediabunny/-/mediabunny-1.66.7.tgz' \
  --outfile="$dest/muxer.js"
cp node_modules/mediabunny/LICENSE "$dest/MPL-2.0.txt"
