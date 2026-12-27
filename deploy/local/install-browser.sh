#!/bin/sh
# Installs the pinned headless Chromium (Google's "Chrome for Testing" headless
# shell) into the managed directory the gateway reads (-browser-dir, H9.1a),
# and writes manifest.json with its absolute path. The download is checked
# against the SHA-256 below before anything is unpacked.
# Usage: install-browser.sh [target-dir]
# Default target: $AMADEUS_BROWSER_DIR or ~/.amadeus/browser. macOS only (the
# browser never runs without its cage, which is macOS's).
set -eu

VERSION="159.0.8154.112"
SHA_ARM64="8f64b835cbc04ab0a6f6cf014fcf5b1acd97bc386045e96d5e3d8fddc9714a54"
SHA_X64="07deeee4d25bd2e561f7c5c215dd777e0d691f2088956f73d473323a8d3075a8"

target="${1:-${AMADEUS_BROWSER_DIR:-$HOME/.amadeus/browser}}"
case "$target" in
  /*) ;;
  *) echo "hata: hedef dizin mutlak yol olmalı: $target" >&2; exit 1 ;;
esac
case "$target" in
  *\"* | *\\* | *'
'*) echo "hata: yol JSON için güvenli değil: $target" >&2; exit 1 ;;
esac
[ "$(uname -s)" = Darwin ] || { echo "hata: yalnız macOS" >&2; exit 1; }
case "$(uname -m)" in
  arm64) platform=mac-arm64; sha=$SHA_ARM64 ;;
  x86_64) platform=mac-x64; sha=$SHA_X64 ;;
  *) echo "hata: desteklenmeyen işlemci" >&2; exit 1 ;;
esac

# A link in these places would send the install (and the pruning) elsewhere.
refuse_link() {
  if [ -L "$1" ]; then
    echo "hata: $1 sembolik bağ, kurulum reddedildi" >&2
    exit 1
  fi
}
refuse_link "$target"
refuse_link "$target/versions"
refuse_link "$target/manifest.json"

parent=$(dirname "$target")
mkdir -p "$parent"
tmp=$(mktemp -d "$parent/.install-browser.XXXXXX")
manifest_tmp=""
cleanup() {
  rm -rf "$tmp"
  [ -z "$manifest_tmp" ] || rm -f "$manifest_tmp"
}
trap cleanup EXIT INT TERM

name="chrome-headless-shell-$platform"
echo "Chromium $VERSION indiriliyor..."
curl -fsSL --proto '=https' --max-time 600 -o "$tmp/browser.zip" \
  "https://storage.googleapis.com/chrome-for-testing-public/$VERSION/$platform/$name.zip"
echo "$sha  $tmp/browser.zip" | shasum -a 256 -c - >/dev/null || { echo "hata: indirilen dosyanın özeti tutmuyor" >&2; exit 1; }
mkdir "$tmp/stage"
unzip -q "$tmp/browser.zip" -d "$tmp/stage"
[ -x "$tmp/stage/$name/chrome-headless-shell" ] || { echo "hata: tarayıcı arşivde yok" >&2; exit 1; }

stamp=$(date +%Y%m%d%H%M%S)
version_dir="$target/versions/$stamp"
mkdir -p "$target/versions"
refuse_link "$target"
refuse_link "$target/versions"
[ ! -e "$version_dir" ] || { echo "hata: $version_dir zaten var, bir saniye sonra tekrar dene" >&2; exit 1; }
mv "$tmp/stage" "$version_dir"

manifest_tmp=$(mktemp "$target/.manifest.json.XXXXXX")
printf '{"version":1,"chromium":{"path":"%s","release":"%s"}}\n' \
  "$version_dir/$name/chrome-headless-shell" "$VERSION" > "$manifest_tmp"
chmod 644 "$manifest_tmp"
refuse_link "$target/manifest.json"
mv -f "$manifest_tmp" "$target/manifest.json"
manifest_tmp=""

# Keep this install and the one before it. Only real directories named by a 14
# digit time stamp are touched.
kept=0
for old_name in $(ls -1r "$target/versions"); do
  case "$old_name" in
    *[!0-9]*) continue ;;
  esac
  [ "${#old_name}" -eq 14 ] || continue
  old="$target/versions/$old_name"
  [ -d "$old" ] && [ ! -L "$old" ] || continue
  [ "$old" = "$version_dir" ] && continue
  kept=$((kept + 1))
  if [ "$kept" -gt 1 ]; then rm -rf "$old"; fi
done

echo "tamam: $target/manifest.json yazıldı"
