#!/usr/bin/env bash
# Verify a staged local release manifest and its detached SHA-256 manifest.
set -euo pipefail

if [[ $# -ne 3 ]]; then
    printf 'usage: %s VERSION SOURCE_COMMIT RELEASE_DIRECTORY\n' "$0" >&2
    exit 2
fi

VERSION="$1"
COMMIT="$2"
DIRECTORY="$3"
MANIFEST="$DIRECTORY/RELEASE_MANIFEST.json"
SUMS="$DIRECTORY/SHA256SUMS.txt"
[[ -s "$MANIFEST" && -s "$SUMS" ]] || { printf 'release manifest or SHA256SUMS is missing\n' >&2; exit 1; }
VERSION="$VERSION" COMMIT="$COMMIT" MANIFEST="$MANIFEST" SUMS="$SUMS" node - <<'NODE'
const fs = require('fs');
const path = require('path');
const manifest = JSON.parse(fs.readFileSync(process.env.MANIFEST, 'utf8'));
const base = `unbound-v${process.env.VERSION}`;
const expected = new Map([
  [`${base}-windows-amd64.zip`, 'windows'],
  [`${base}-macos-universal.zip`, 'macos'],
  [`${base}-macos-universal.dmg`, 'macos'],
  [`${base}-macOS-Installer.pkg`, 'macos'],
  [`${base}-linux-amd64.tar.gz`, 'linux'],
]);
if (manifest.version !== process.env.VERSION || manifest.source_commit !== process.env.COMMIT || manifest.tag !== `v${process.env.VERSION}` || manifest.build_channel !== 'release' || !Array.isArray(manifest.artifacts) || manifest.artifacts.length !== expected.size) process.exit(1);
for (const file of fs.readdirSync(path.dirname(process.env.MANIFEST), {withFileTypes: true})) {
  if (!file.isFile() || (!expected.has(file.name) && !['SHA256SUMS.txt', 'RELEASE_MANIFEST.json'].includes(file.name))) {
    throw new Error(`unexpected release entry: ${file.name}`);
  }
}
const sums = new Set();
for (const artifact of manifest.artifacts) {
  const platform = expected.get(artifact.name);
  if (!platform || artifact.platform !== platform || !/^[a-f0-9]{64}$/.test(artifact.sha256) || artifact.architecture !== (platform === 'macos' ? 'universal' : 'amd64') || !artifact.build_host_role || !artifact.built_at || artifact.experimental !== (platform === 'linux')) process.exit(1);
  expected.delete(artifact.name);
  sums.add(`${artifact.sha256}  ${artifact.name}`);
}
for (const line of fs.readFileSync(process.env.SUMS, 'utf8').trimEnd().split(/\r?\n/)) {
  if (!sums.delete(line)) throw new Error(`unexpected or mismatched release checksum: ${line}`);
}
if (sums.size) throw new Error('incomplete release checksums');
NODE
(
    cd "$DIRECTORY"
    if command -v shasum >/dev/null 2>&1; then
        shasum -a 256 -c SHA256SUMS.txt
    else
        sha256sum -c SHA256SUMS.txt
    fi
)
printf 'LOCAL_RELEASE_ARTIFACT_VERIFICATION=PASS directory=%s\n' "$DIRECTORY"
