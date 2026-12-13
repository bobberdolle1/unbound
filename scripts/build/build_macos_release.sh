#!/usr/bin/env bash
# Build, sanitize, sign, package, and smoke-test one universal macOS release.
# Usage: scripts/build/build_macos_release.sh [version]
# Environment: UNBOUND_BUILD_COMMIT=<sha>, UNBOUND_BUILD_DIRTY=false,
# UNBOUND_BUILD_CHANNEL=release
set -euo pipefail

export PATH="${GOPATH:-$HOME/go}/bin:$HOME/go/bin:/opt/homebrew/bin:/usr/local/go/bin:/usr/local/bin:$PATH"
export CGO_LDFLAGS="-framework UniformTypeIdentifiers ${CGO_LDFLAGS:-}"

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
VERSION="${1:-$(node -p "require('$ROOT/wails.json').info.productVersion")}"
BUILD_COMMIT="${UNBOUND_BUILD_COMMIT:-$(git -C "$ROOT" rev-parse --verify HEAD 2>/dev/null || printf 'unknown')}"
BUILD_DIRTY="${UNBOUND_BUILD_DIRTY:-false}"
BUILD_CHANNEL="${UNBOUND_BUILD_CHANNEL:-release}"
DIST="$ROOT/release"
APP=""
WORK=""
DMG_STAGE=""
SMOKE=""
PKG_SMOKE=""

cleanup() {
  local exit_code=$?
  [ -n "$WORK" ] && rm -rf "$WORK"
  [ -n "$DMG_STAGE" ] && rm -rf "$DMG_STAGE"
  [ -n "$SMOKE" ] && rm -rf "$SMOKE"
  [ -n "$PKG_SMOKE" ] && rm -rf "$PKG_SMOKE"
  exit "$exit_code"
}
trap cleanup EXIT

require_version() {
  local expected="$1"
  test "$(node -p "require('$ROOT/wails.json').info.productVersion")" = "$expected"
  test "$(sed -n 's/^var Version = "\(.*\)"$/\1/p' "$ROOT/engine/version.go")" = "$expected"
}

unsafe_xattrs() {
  local bundle="$1"
  # xattr -r visits descendants but does not clear the bundle root itself.
  # Clear root and descendants explicitly.
  xattr -d com.apple.FinderInfo "$bundle" 2>/dev/null || true
  xattr -rd com.apple.FinderInfo "$bundle" 2>/dev/null || true
  xattr -d com.apple.ResourceFork "$bundle" 2>/dev/null || true
  xattr -rd com.apple.ResourceFork "$bundle" 2>/dev/null || true
  xattr -d com.apple.quarantine "$bundle" 2>/dev/null || true
  xattr -rd com.apple.quarantine "$bundle" 2>/dev/null || true
}

require_tools() {
  local cmd
  for cmd in go node npm wails codesign pkgbuild productbuild hdiutil ditto xattr shasum python3 lipo; do
    command -v "$cmd" >/dev/null 2>&1 || {
      echo "Required macOS release build tool '$cmd' is not installed or not in PATH" >&2
      exit 1
    }
  done
}

find_bundle() {
  if test -d "$ROOT/build/bin/unbound.app"; then
    printf '%s\n' "$ROOT/build/bin/unbound.app"
  elif test -d "$ROOT/build/bin/Unbound.app"; then
    printf '%s\n' "$ROOT/build/bin/Unbound.app"
  else
    return 1
  fi
}

require_tools
require_version "$VERSION"
rm -rf "$DIST" "$ROOT/build/bin"
mkdir -p "$DIST"

# Install exact locked frontend dependencies cleanly via npm ci first so
# `wails build` does not mutate frontend/package-lock.json on fresh hosts.
(
  cd "$ROOT/frontend"
  npm ci --no-audit --no-fund
)

# Wails currently signs the generated app before callers can sanitize
# FileProvider-created FinderInfo. Keep the generated bundle only when its
# build reached packaging; then replace that failed ad-hoc signing step below.
set +e
(
  cd "$ROOT"
  wails build -platform darwin/universal -clean \
    -ldflags "-X unbound/engine.Version=$VERSION -X unbound/engine.BuildCommit=$BUILD_COMMIT -X unbound/engine.BuildDirty=$BUILD_DIRTY -X unbound/engine.BuildChannel=$BUILD_CHANNEL"
)
WAILS_STATUS=$?
set -e
RAW_APP="$(find_bundle)" || {
  echo "Wails produced no app bundle" >&2
  exit "$WAILS_STATUS"
}
# The project tree is under a macOS File Provider. Its metadata daemon can
# reattach FinderInfo under build/bin after removal, so sign and package a
# copied bundle in a non-FileProvider temporary directory.
WORK="$(mktemp -d)"
APP="$WORK/Unbound.app"
ditto "$RAW_APP" "$APP"
unsafe_xattrs "$APP"
mkdir -p "$APP/Contents/Resources"
cp "$ROOT/engine/third_party/GOLUA_LICENSE.txt" "$APP/Contents/Resources/"
codesign --force --deep --options runtime \
  --entitlements "$ROOT/build/darwin/entitlements.plist" --sign - "$APP"
codesign --verify --deep --strict --verbose=2 "$APP"

NAME="unbound-v${VERSION}-macos-universal"
BUNDLE="$WORK/$NAME"
mkdir -p "$BUNDLE"
ditto "$APP" "$BUNDLE/Unbound.app"
unsafe_xattrs "$BUNDLE/Unbound.app"
cp "$ROOT/README.md" "$ROOT/LICENSE" "$BUNDLE/"
cp "$ROOT/engine/third_party/ZAPRET_LICENSE.txt" "$ROOT/engine/third_party/GOLUA_LICENSE.txt" "$BUNDLE/"
cp "$ROOT/engine/ENGINE_PROVENANCE.json" "$BUNDLE/"
cp "$ROOT/scripts/control_macOS/"*.command "$BUNDLE/"
chmod +x "$BUNDLE/"*.command
(
  cd "$BUNDLE"
  shasum -a 256 README.md LICENSE ZAPRET_LICENSE.txt GOLUA_LICENSE.txt ENGINE_PROVENANCE.json \
    *.command > BUNDLE_SHA256SUMS.txt
)
ditto -c -k --keepParent "$BUNDLE" "$DIST/$NAME.zip"

DMG_STAGE="$(mktemp -d)"
ditto "$APP" "$DMG_STAGE/Unbound.app"
unsafe_xattrs "$DMG_STAGE/Unbound.app"
ln -s /Applications "$DMG_STAGE/Applications"
hdiutil create -volname UNBOUND -srcfolder "$DMG_STAGE" -ov -format UDZO "$DIST/$NAME.dmg"

bash "$ROOT/scripts/build/build_pkg.sh" "$APP" "$DIST/unbound-v${VERSION}-macOS-Installer.pkg" "$VERSION"

SMOKE="$(mktemp -d)"
ditto -x -k "$DIST/$NAME.zip" "$SMOKE"
SMOKE_APP="$SMOKE/$NAME/Unbound.app"
test -x "$SMOKE_APP/Contents/MacOS/Unbound"
ARCHS="$(lipo -archs "$SMOKE_APP/Contents/MacOS/Unbound")"
case " $ARCHS " in
  *" x86_64 "*) ;;
  *) echo "Universal macOS binary missing x86_64 slice (got: $ARCHS)" >&2; exit 1 ;;
esac
case " $ARCHS " in
  *" arm64 "*) ;;
  *) echo "Universal macOS binary missing arm64 slice (got: $ARCHS)" >&2; exit 1 ;;
esac
test -f "$SMOKE/$NAME/ZAPRET_LICENSE.txt"
test -f "$SMOKE/$NAME/GOLUA_LICENSE.txt"
codesign --verify --deep --strict --verbose=2 "$SMOKE_APP"
"$SMOKE_APP/Contents/MacOS/Unbound" --version | grep -F "$VERSION"

PKG_SMOKE="$(mktemp -d)"
rmdir "$PKG_SMOKE"
pkgutil --expand-full "$DIST/unbound-v${VERSION}-macOS-Installer.pkg" "$PKG_SMOKE"
(
  cd "$DIST"
  shasum -a 256 "$NAME.zip" "$NAME.dmg" "unbound-v${VERSION}-macOS-Installer.pkg" > SHA256SUMS.txt
)
printf 'macOS release artifacts verified in %s\n' "$DIST"
