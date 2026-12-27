#!/bin/zsh

set -eu

readonly PROJECT_DIR="${0:A:h:h:h}"
readonly BACKEND_DIR="$PROJECT_DIR/apps/dashboard/backend"
readonly KEYCHAIN_SERVICE="local.amadeus.gateway"
readonly LOG_DIR="$HOME/Library/Application Support/@amadeus/backend"
readonly GITHUB_OAUTH_CLIENT_SECRET_FILE="$PROJECT_DIR/.secrets/github-oauth-client-secret.txt"
readonly GITHUB_OAUTH_CLIENT_ID_FILE="$PROJECT_DIR/.secrets/github-oauth-client-id.txt"

export PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
export NODE_ENV=production
export AMADEUS_GATEWAY_URL=http://127.0.0.1:8080
export AMADEUS_GATEWAY_TOKEN="$(/usr/bin/security find-generic-password -w -s "$KEYCHAIN_SERVICE")"
# Without this the backend still starts, but /github/device/poll (and every
# other GitHub OAuth device-flow route) 500s - found live twice (2026-09-04,
# 2026-09-13) because this launcher never read it, only a one-off manual
# restart with the env var set by hand ever fixed it.
# Your own GitHub OAuth app; without these files GitHub sign-in is off.
if [[ -r "$GITHUB_OAUTH_CLIENT_ID_FILE" ]]; then
  export GITHUB_OAUTH_CLIENT_ID="$(<"$GITHUB_OAUTH_CLIENT_ID_FILE")"
fi
if [[ -r "$GITHUB_OAUTH_CLIENT_SECRET_FILE" ]]; then
  export GITHUB_OAUTH_CLIENT_SECRET="$(<"$GITHUB_OAUTH_CLIENT_SECRET_FILE")"
fi
# No service credential here; backend requests still require a user/device token.
unset AMADEUS_TASKS_TOKEN AMADEUS_TASKS_VPS_URL

# The phone's way in (deploy/local/phone-connection.sh writes the file): the
# Mac's name in the owner's private Tailscale network. No file, no way in.
unset AMADEUS_PHONE_HOST
readonly PHONE_HOST_FILE="${HOME}/.amadeus/phone-host"
if [[ -f "$PHONE_HOST_FILE" ]]; then
  phone_host="$(/usr/bin/head -n 1 "$PHONE_HOST_FILE")"
  if [[ "$phone_host" =~ '^[a-z0-9-]+(\.[a-z0-9-]+)*\.ts\.net$' ]]; then
    export AMADEUS_PHONE_HOST="$phone_host"
  fi
fi

mkdir -p "$LOG_DIR"
cd "$BACKEND_DIR"
exec /opt/homebrew/bin/node dist/main.js >>"$LOG_DIR/stdout.log" 2>>"$LOG_DIR/stderr.log"
