#!/usr/bin/env bash
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TMP_TEST="$(mktemp -d)"
trap 'rm -rf "$TMP_TEST"' EXIT
mkdir "$TMP_TEST/bin"
cat >"$TMP_TEST/bin/docker" <<'DOCKER'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
  info) [ "${TEST_DAEMON:-ok}" = ok ] ;;
  compose)
    shift
    if [ "${1:-}" = version ]; then exit 0; fi
    [ "${1:-}" = --env-file ] && [ "$2" = "$AMADEUS_ENV_FILE" ] || exit 2
    shift 2
    [ "${1:-}" = -f ] || exit 3
    shift 2
    [ "${1:-}" = config ] || exit 4
    [ "${TEST_CONFIG:-ok}" = ok ] || { echo 'synthetic-secret' >&2; exit 1; }
    case "${2:-}" in
      --quiet) ;;
      --environment) cat "$AMADEUS_ENV_FILE" ;;
      '')
        echo 'services:'
        for service in backend gateway; do
          printf '  %s:\n    environment:\n' "$service"
          while IFS='=' read -r key value; do printf '      %s: %s\n' "$key" "$value"; done < "$AMADEUS_ENV_FILE"
        done
        ;;
      *) exit 4 ;;
    esac
    ;;
  *) exit 5 ;;
esac
DOCKER
chmod +x "$TMP_TEST/bin/docker"
export PATH="$TMP_TEST/bin:$PATH"
export AMADEUS_ENV_FILE="$TMP_TEST/test.env"
cat >"$AMADEUS_ENV_FILE" <<'ENV'
AMADEUS_OWNER_USERNAME=owner
AMADEUS_OWNER_PASSWORD_HASH='synthetic-secret'
AMADEUS_GATEWAY_TOKEN='synthetic-token'
AMADEUS_TASKS_TOKEN='synthetic-token'
AMADEUS_PUBLIC_HOSTS=localhost
AMADEUS_SITE_ADDRESS=http://localhost
ENV
printf 'LARGE_FIXTURE=' >> "$AMADEUS_ENV_FILE"
printf '%0200000d\n' 0 >> "$AMADEUS_ENV_FILE"
"$HERE/prod.sh" preflight >"$TMP_TEST/out" 2>&1
if grep -q 'synthetic' "$TMP_TEST/out"; then echo 'secret leaked' >&2; exit 1; fi
if TEST_CONFIG=bad "$HERE/prod.sh" preflight >"$TMP_TEST/out" 2>&1; then echo 'bad config accepted' >&2; exit 1; fi
if grep -q 'synthetic' "$TMP_TEST/out"; then echo 'config error leaked' >&2; exit 1; fi
if TEST_DAEMON=bad "$HERE/prod.sh" preflight >"$TMP_TEST/out" 2>&1; then echo 'unavailable daemon accepted' >&2; exit 1; fi
sed '/^AMADEUS_GATEWAY_TOKEN=/d' "$AMADEUS_ENV_FILE" >"$TMP_TEST/missing.env"
if AMADEUS_ENV_FILE="$TMP_TEST/missing.env" "$HERE/prod.sh" preflight >"$TMP_TEST/out" 2>&1; then echo 'missing token accepted' >&2; exit 1; fi
if AMADEUS_GATEWAY_TOKEN=synthetic-token AMADEUS_ENV_FILE="$TMP_TEST/missing.env" "$HERE/prod.sh" preflight >"$TMP_TEST/out" 2>&1; then echo 'shell token masked missing service value' >&2; exit 1; fi
echo 'preflight tests passed'
