#!/bin/sh
# Dev compose starts this as root: a volume that another container created first
# (the backend, which shares the accounts directory) is root-owned, so fix the
# two directories the gateway must write, then drop to the unprivileged user for
# good. The production compose already starts as node (its volume-init service
# owns the volumes), so there is nothing to fix or drop.
set -eu
prepare() {
  mkdir -p /gateway/workspaces/worktrees /gateway/browser
  # Caches commands may fill; the cage opens only those that exist.
  mkdir -p /gateway/home/.cache /gateway/home/.npm /gateway/home/go/pkg
  # The browser is part of the image; the links follow it after an update.
  ln -sfn /opt/amadeus-browser/versions /gateway/browser/versions
  ln -sf /opt/amadeus-browser/manifest.json /gateway/browser/manifest.json
}
if [ "$(id -u)" != "0" ]; then
  prepare
  exec "$@"
fi
prepare
chown node:node /gateway /gateway/accounts /gateway/workspaces /gateway/workspaces/worktrees /gateway/browser \
  /gateway/home /gateway/home/.cache /gateway/home/.npm /gateway/home/go /gateway/home/go/pkg
exec setpriv --reuid=node --regid=node --init-groups -- "$@"
