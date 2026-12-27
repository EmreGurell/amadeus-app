#!/bin/sh
# Installs the pinned language servers (gopls, typescript-language-server) into
# the managed directory the gateway reads (-lsp-dir, H8.4a), and writes
# manifest.json with absolute paths. Usage: install-lsp.sh [target-dir]
# Default target: $AMADEUS_LSP_DIR or ~/.amadeus/lsp. Installs scripts-off
# (npm --ignore-scripts); the cache/ directory of an old install is kept.
set -eu

GOPLS_VERSION="v0.25.0"
TSLS_VERSION="6.1.0"
TS_VERSION="6.0.3"

target="${1:-${AMADEUS_LSP_DIR:-$HOME/.amadeus/lsp}}"
case "$target" in
  /*) ;;
  *) echo "hata: hedef dizin mutlak yol olmalı: $target" >&2; exit 1 ;;
esac

# A target that is, or holds in these places, a symbolic link would send the
# install (and the pruning below) somewhere else: refuse it.
refuse_link() {
  if [ -L "$1" ]; then
    echo "hata: $1 sembolik bağ, kurulum reddedildi" >&2
    exit 1
  fi
}
refuse_link "$target"
refuse_link "$target/versions"
refuse_link "$target/manifest.json"
refuse_link "$target/.manifest.json.new"

for tool in go node npm; do
  command -v "$tool" >/dev/null 2>&1 || { echo "hata: $tool bulunamadı (PATH)" >&2; exit 1; }
done
# command -v answers with the path as PATH names it. A symbolic link is written
# as it is, never resolved: Homebrew's /opt/homebrew/bin/go points into a
# versioned Cellar directory that an upgrade removes, the link itself stays.
go_bin=$(command -v go)
node_bin=$(command -v node)
case "$go_bin" in /*) ;; *) echo "hata: go mutlak yola çözülemedi" >&2; exit 1 ;; esac
case "$node_bin" in /*) ;; *) echo "hata: node mutlak yola çözülemedi" >&2; exit 1 ;; esac

# Absolute paths go into JSON: refuse characters that would need escaping.
json_safe() {
  case "$1" in
    *\"* | *\\* | *'
'*) echo "hata: yol JSON için güvenli değil: $1" >&2; exit 1 ;;
  esac
}

parent=$(dirname "$target")
mkdir -p "$parent"
tmp=$(mktemp -d "$parent/.install-lsp.XXXXXX")
manifest_tmp=""
cleanup() {
  rm -rf "$tmp"
  [ -z "$manifest_tmp" ] || rm -f "$manifest_tmp"
}
trap cleanup EXIT INT TERM

stage="$tmp/stage"
mkdir -p "$stage/go-bin" "$stage/ts"

echo "gopls $GOPLS_VERSION kuruluyor..."
GOBIN="$stage/go-bin" GOFLAGS=-mod=mod go install "golang.org/x/tools/gopls@$GOPLS_VERSION"

echo "typescript-language-server $TSLS_VERSION ve typescript $TS_VERSION kuruluyor..."
npm install --ignore-scripts --no-audit --no-fund --prefix "$stage/ts" \
  "typescript@$TS_VERSION" "typescript-language-server@$TSLS_VERSION"

[ -x "$stage/go-bin/gopls" ] || { echo "hata: gopls kurulmadı" >&2; exit 1; }
server_rel="ts/node_modules/typescript-language-server/lib/cli.mjs"
tsserver_rel="ts/node_modules/typescript/lib/tsserver.js"
[ -f "$stage/$server_rel" ] || { echo "hata: typescript-language-server kurulmadı" >&2; exit 1; }
[ -f "$stage/$tsserver_rel" ] || { echo "hata: tsserver kurulmadı" >&2; exit 1; }

# The final location of this install; the manifest names it, never the stage.
stamp=$(date +%Y%m%d%H%M%S)
version_dir="$target/versions/$stamp"
gopls_path="$version_dir/go-bin/gopls"
server_path="$version_dir/$server_rel"
tsserver_path="$version_dir/$tsserver_rel"
for p in "$go_bin" "$node_bin" "$gopls_path" "$server_path" "$tsserver_path"; do json_safe "$p"; done

mkdir -p "$target/versions"
refuse_link "$target"
refuse_link "$target/versions"
[ ! -e "$version_dir" ] || { echo "hata: $version_dir zaten var, bir saniye sonra tekrar dene" >&2; exit 1; }
mv "$stage" "$version_dir"

# A private name made in the target itself (mktemp creates it new, it follows
# no link and is on the target's filesystem, so the rename is atomic).
manifest_tmp=$(mktemp "$target/.manifest.json.XXXXXX")
printf '{"version":1,"go":{"gopls":"%s","go":"%s"},"typescript":{"node":"%s","server":"%s","tsserver":"%s"}}\n' \
  "$gopls_path" "$go_bin" "$node_bin" "$server_path" "$tsserver_path" > "$manifest_tmp"
chmod 644 "$manifest_tmp"
refuse_link "$target/manifest.json"
mv -f "$manifest_tmp" "$target/manifest.json"
manifest_tmp=""

# Keep this install and the one before it; drop older ones. Only real
# directories named by a 14 digit time stamp are touched: a link, a file or any
# other name under versions/ is not this script's.
kept=0
for name in $(ls -1r "$target/versions"); do
  case "$name" in
    *[!0-9]*) continue ;;
  esac
  [ "${#name}" -eq 14 ] || continue
  old="$target/versions/$name"
  [ -d "$old" ] && [ ! -L "$old" ] || continue
  [ "$old" = "$version_dir" ] && continue
  kept=$((kept + 1))
  if [ "$kept" -gt 1 ]; then rm -rf "$old"; fi
done

echo "tamam: $target/manifest.json yazıldı"
