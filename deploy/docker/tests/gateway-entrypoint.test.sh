#!/usr/bin/env bash
set -euo pipefail
HERE=$(cd "$(dirname "$0")/.." && pwd)
TEMP_DIR=$(mktemp -d)
trap 'rm -rf "$TEMP_DIR"' EXIT
mkdir -p "$TEMP_DIR/bin" "$TEMP_DIR/gateway/accounts"
# Exercise the real entrypoint in an isolated volume-shaped directory.
sed "s|/gateway|$TEMP_DIR/gateway|g" "$HERE/gateway-entrypoint.sh" > "$TEMP_DIR/entrypoint.sh"
cat > "$TEMP_DIR/bin/id" <<'SH'
#!/bin/sh
printf '%s\n' "$TEST_UID"
SH
cat > "$TEMP_DIR/bin/chown" <<'SH'
#!/bin/sh
printf 'chown\n' >> "$TEST_RECORD"
SH
cat > "$TEMP_DIR/bin/setpriv" <<'SH'
#!/bin/sh
while [ "$1" != '--' ]; do shift; done
shift
exec "$@"
SH
chmod +x "$TEMP_DIR/bin/"*
export PATH="$TEMP_DIR/bin:$PATH" TEST_RECORD="$TEMP_DIR/record"
for TEST_UID in 1000 0; do
  export TEST_UID
  rm -rf "$TEMP_DIR/gateway/workspaces"
  sh "$TEMP_DIR/entrypoint.sh" sh -c '[ -d "$1/workspaces/worktrees" ] && [ -L "$1/browser/manifest.json" ] && [ -L "$1/browser/versions" ] && [ "$2" = forwarded ]' _ "$TEMP_DIR/gateway" forwarded
done
test -s "$TEST_RECORD"
rm -rf "$TEMP_DIR/gateway/workspaces"
touch "$TEMP_DIR/gateway/workspaces"
if TEST_UID=1000 sh "$TEMP_DIR/entrypoint.sh" sh -c 'touch "$1/should-not-run"' _ "$TEMP_DIR" >/dev/null 2>&1; then
  echo 'entrypoint accepted an unusable workspace' >&2; exit 1
fi
test ! -e "$TEMP_DIR/should-not-run"
echo 'gateway entrypoint tests passed'
