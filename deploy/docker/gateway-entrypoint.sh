#!/bin/sh
# Dev compose starts this as root: a volume that another container created first
# (the backend, which shares the accounts directory) is root-owned, so fix the
# two directories the gateway must write, then drop to the unprivileged user for
# good. The production compose already starts as node (its volume-init service
# owns the volumes), so there is nothing to fix or drop.
set -eu
if [ "$(id -u)" != "0" ]; then
  mkdir -p /gateway/workspaces/worktrees
  exec "$@"
fi
mkdir -p /gateway/workspaces/worktrees
chown node:node /gateway /gateway/accounts /gateway/workspaces /gateway/workspaces/worktrees
exec setpriv --reuid=node --regid=node --init-groups -- "$@"
