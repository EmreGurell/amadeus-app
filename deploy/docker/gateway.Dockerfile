# The Amadeus gateway for the remote server (S1). Build context is the repo
# root; gateway.Dockerfile.dockerignore keeps it to the Go sources.
#
# The gateway runs next to the backend in one network namespace (see
# remote-dev.compose.yml), so it keeps its loopback-only listener and needs no
# TLS of its own; clients reach it only through the backend's /gateway proxy.
#
# claude/codex are not part of the image unless asked for, so a chat turn on a
# bare build fails with "command not found". To include them name the npm
# packages at build time:
#   docker compose ... build --build-arg AGENT_CLIS="<package> <package>" gateway

FROM golang:1.26.6-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal ./internal
COPY apps/gateway ./apps/gateway
# modernc.org/sqlite is pure Go, so the binary needs no libc of its own.
RUN CGO_ENABLED=0 go build -trimpath -o /out/amadeus-gateway ./apps/gateway/cmd/gateway

FROM node:22-bookworm-slim AS runtime
ARG AGENT_CLIS=""
# git: task worktrees and vault clones. node/npm come with the base image so
# the CLIs above can be installed in the same step.
RUN apt-get update \
    && apt-get install -y --no-install-recommends git ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && if [ -n "$AGENT_CLIS" ]; then npm install -g $AGENT_CLIS; fi
COPY --from=build /out/amadeus-gateway /usr/local/bin/amadeus-gateway

# Everything the gateway writes lives under /gateway (a volume in compose).
# /gateway/accounts is also mounted read-only into the backend at the same
# path: the backend reads a finished login's identity from the config dir the
# gateway reports.
RUN mkdir -p /gateway/home /gateway/state /gateway/workspaces /gateway/accounts \
    && chown -R node:node /gateway
COPY deploy/docker/gateway-entrypoint.sh /usr/local/bin/gateway-entrypoint
# Starts as root only to fix volume ownership, then runs as node.
ENTRYPOINT ["gateway-entrypoint"]
ENV HOME=/gateway/home
ENV GIT_TERMINAL_PROMPT=0
WORKDIR /gateway

# Rosters (accounts, agents, skills) come from the backend in the same
# namespace; AMADEUS_TASKS_TOKEN authenticates those fetches and
# AMADEUS_GATEWAY_TOKEN guards the gateway's own API. Both come from the
# environment (compose env_file), never from the image.
CMD ["amadeus-gateway", \
     "-addr", "127.0.0.1:8080", \
     "-behind-tls-proxy", \
     "-allow-insecure=false", \
     "-allowed-origins", "none", \
     "-allowed-workdir-roots", "/gateway/workspaces", \
     "-tasks-source", "http://127.0.0.1:3100", \
     "-accounts-source", "http://127.0.0.1:3100", \
     "-agents-source", "http://127.0.0.1:3100", \
     "-skills-source", "http://127.0.0.1:3100", \
     "-accounts-cache", "/gateway/state/accounts.cache.yaml", \
     "-agents-cache", "/gateway/state/agents.cache.yaml", \
     "-skills-cache", "/gateway/state/skills.cache.yaml", \
     "-vault-config", "/gateway/state/vault-config.json", \
     "-approval-log", "/gateway/state/approvals.jsonl", \
     "-user-profile", "/gateway/state/user-profile.json", \
     "-attachments-dir", "/gateway/state/attachments", \
     "-accounts-config-base-dir", "/gateway/accounts", \
     "-receipt-dir", "/gateway/receipts", \
     "-harness-dir", "/gateway/harness", \
     "-secrets-dir", "/gateway/.secrets", \
     "-vault-clone", "/gateway/vault-clone", \
     "-worktree-base-dir", "/gateway/workspaces/worktrees", \
     "-skills-dir", "/gateway/skills"]
