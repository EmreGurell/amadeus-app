#!/bin/zsh

set -eu

readonly PROJECT_DIR="${0:A:h:h:h}"
readonly GATEWAY_BIN="$HOME/.local/bin/amadeus-gateway"
readonly KEYCHAIN_SERVICE="local.amadeus.gateway"
# Separate service: existing gateway-bearer lookups select by service alone.
readonly BACKEND_KEYCHAIN_SERVICE="${KEYCHAIN_SERVICE}.backend"
readonly LOG_DIR="$HOME/Library/Application Support/@amadeus/gateway"
readonly LOCAL_BACKEND_URL="http://127.0.0.1:3100"
readonly BACKEND_WAIT_ATTEMPTS=100

export PATH="$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
export GIT_TERMINAL_PROMPT=0
export AMADEUS_GATEWAY_TOKEN="$(/usr/bin/security find-generic-password -w -s "$KEYCHAIN_SERVICE")"

# H5.2e: what the NEXT start runs outside the Bash cage: these launcher scripts
# and the backend build. With the cage on, a command may not rewrite them. An
# environment variable, never a flag: an older gateway binary ignores it, but
# would refuse to start on a flag it does not know. Inert while the cage is off.
# H5.2f: .secrets holds the GitHub OAuth secret the backend launcher reads. This
# list only closes WRITES; reads are closed by -secrets-dir below (same path).
# Colon separated; a value already set keeps its entries.
export AMADEUS_BASH_SANDBOX_PROTECT="${AMADEUS_BASH_SANDBOX_PROTECT:+$AMADEUS_BASH_SANDBOX_PROTECT:}$PROJECT_DIR/deploy/local:$PROJECT_DIR/apps/dashboard/backend/dist:$PROJECT_DIR/.secrets"

# H6.2: a sub-agent may work in its own git worktree when the main agent asks for
# it. Environment variables for the same reason as above. The directory lies
# outside every project (a worktree inside the parent's repository is refused) and
# under the allowed workdir root. Set AMADEUS_WORKER_WORKTREES=0 to turn it off.
export AMADEUS_WORKER_WORKTREES="${AMADEUS_WORKER_WORKTREES:-1}"
export AMADEUS_WORKER_WORKTREE_DIR="${AMADEUS_WORKER_WORKTREE_DIR:-$HOME/Documents/amadeus-workers}"

# H6.2c/d: the chat's task board is shared with the sub-agents it invites (they
# report on it and may take free tasks). Set AMADEUS_SHARED_TASKS=0 to turn it off.
export AMADEUS_SHARED_TASKS="${AMADEUS_SHARED_TASKS:-1}"

# H6.3a: the main chat gets Explore, a read-only project search done by a cheap
# sub-agent whose model the gateway picks. Set AMADEUS_EXPLORE=0 to turn it off.
export AMADEUS_EXPLORE="${AMADEUS_EXPLORE:-1}"
# H3.5a: Explore can also search the internet (where: web), with the Claude
# account and no search key. Set AMADEUS_EXPLORE_WEB=0 to turn it off.
export AMADEUS_EXPLORE_WEB="${AMADEUS_EXPLORE_WEB:-1}"
# H7.4a: the Workflow tool (a script the model writes calls the read-only
# tools; intermediate results stay out of the context). AMADEUS_WORKFLOW=0
# turns it off.
export AMADEUS_WORKFLOW="${AMADEUS_WORKFLOW:-1}"
# H8.2-4: the bot may suggest a plugin; it opens a card, and only the person
# inspects and installs. Set AMADEUS_PLUGIN_REQUEST=0 to turn it off.
export AMADEUS_PLUGIN_REQUEST="${AMADEUS_PLUGIN_REQUEST:-1}"
# H8.3: the bot may list and read the resources of its MCP connectors; a read
# goes through the connector's policy and card. AMADEUS_MCP_RESOURCES=0 turns
# it off.
export AMADEUS_MCP_RESOURCES="${AMADEUS_MCP_RESOURCES:-1}"
# H8.4a: the LSP tool (definitions, references, errors) with the language
# servers deploy/local/install-lsp.sh put in ~/.amadeus/lsp, always in a cage.
# AMADEUS_LSP=0 turns it off.
export AMADEUS_LSP="${AMADEUS_LSP:-1}"
# H9.1a: the Browser tool (opens and reads web pages, screenshots) with the
# headless Chromium deploy/local/install-browser.sh put in ~/.amadeus/browser,
# always in a cage. AMADEUS_BROWSER=0 turns it off.
export AMADEUS_BROWSER="${AMADEUS_BROWSER:-1}"
# H9.1g: the bots chosen in Ayarlar > Güvenlik (none at first) look at and use
# the apps allowed there or on a card. Needs CuaDriver with its macOS
# permissions. AMADEUS_COMPUTER=0 turns it off.
export AMADEUS_COMPUTER="${AMADEUS_COMPUTER:-1}"
# H8.4b: the errors of a file right after the bot edited it, added to the
# edit's result. AMADEUS_LSP_AFTER_EDIT=0 turns it off.
export AMADEUS_LSP_AFTER_EDIT="${AMADEUS_LSP_AFTER_EDIT:-1}"
# H8.5a: a chat started with Claude Code in the terminal can be continued here
# (a copy of it; the terminal's file is only read). AMADEUS_CLAUDE_IMPORT=0
# turns it off.
export AMADEUS_CLAUDE_IMPORT="${AMADEUS_CLAUDE_IMPORT:-1}"

# Amadeus#27 6a-3: centre mode. The retired Electron app set
# AMADEUS_CENTER_URL/_TOKEN when this desktop was connected to the centre with
# its device token; the desktop app (services.rs) does not set them, so this
# branch only runs when they are exported by hand. With them the
# rosters come from the centre (which needs the token on every fetch) and
# the gateway registers itself as an environment. Without them this is the
# local layout: rosters use a dedicated device credential, provisioned by Tauri.
if [[ -n "${AMADEUS_CENTER_URL:-}" ]]; then
  readonly BACKEND_URL="$AMADEUS_CENTER_URL"
  export AMADEUS_TASKS_TOKEN="${AMADEUS_CENTER_TOKEN:-}"
  readonly READY_PATH="/auth/status"
  CENTER_ARGS=(
    -center-url "$AMADEUS_CENTER_URL"
    -environment-id "${AMADEUS_ENVIRONMENT_ID:-pc}"
    -environment-kind pc
  )
else
  readonly BACKEND_URL="$LOCAL_BACKEND_URL"
  export AMADEUS_TASKS_TOKEN="$(/usr/bin/security find-generic-password -w -s "$BACKEND_KEYCHAIN_SERVICE" -a "$LOCAL_BACKEND_URL" 2>/dev/null || true)"
  readonly READY_PATH="/auth/status"
  CENTER_ARGS=()
fi
unset AMADEUS_TASKS_VPS_URL

# The folder of Markdown notes the bots may read: one line with its path. No
# file, no notes folder from here.
NOTES_ARGS=()
if [[ -r "$PROJECT_DIR/.secrets/notes-dir.txt" ]]; then
  NOTES_ARGS=(-vault-read-dir "$(<"$PROJECT_DIR/.secrets/notes-dir.txt")")
fi

mkdir -p "$LOG_DIR"
cd "$PROJECT_DIR"

# The desktop app (services.rs) launches the backend and gateway as sibling
# processes; it waits for backend readiness too, but this check also covers
# a gateway started on its own. The gateway
# snapshots accounts/agents/skills only at startup, so starting a fraction of
# a second first would permanently load a stale cache for this app session.
# (In centre mode the centre is already up; the check just proves reachability.)
for (( attempt = 1; attempt <= BACKEND_WAIT_ATTEMPTS; attempt++ )); do
  if /usr/bin/curl -fsS --max-time 1 "$BACKEND_URL$READY_PATH" >/dev/null 2>&1; then
    break
  fi
  if (( attempt == BACKEND_WAIT_ATTEMPTS )); then
    print -u2 "local-gateway: backend hazır olmadı: $BACKEND_URL"
    exit 1
  fi
  sleep 0.1
done

# First run can reach backend readiness before an account exists. Wait for
# desktop setup/login to provision the gateway device; never start from an
# unauthenticated roster fetch and silently fall back to stale caches.
if [[ -z "${AMADEUS_CENTER_URL:-}" ]]; then
  while [[ -z "$AMADEUS_TASKS_TOKEN" ]]; do
    sleep 0.25
    export AMADEUS_TASKS_TOKEN="$(/usr/bin/security find-generic-password -w -s "$BACKEND_KEYCHAIN_SERVICE" -a "$LOCAL_BACKEND_URL" 2>/dev/null || true)"
  done
fi

exec "$GATEWAY_BIN" \
  -addr 127.0.0.1:8080 \
  "${CENTER_ARGS[@]}" \
  -tasks-source "$BACKEND_URL" \
  -tasks-runner-kind desktop \
  -accounts-source "$BACKEND_URL" \
  -agents-source "$BACKEND_URL" \
  -skills-source "$BACKEND_URL" \
  -accounts-cache "$PROJECT_DIR/accounts.cache.yaml" \
  -agents-cache "$PROJECT_DIR/agents.cache.yaml" \
  -skills-cache "$PROJECT_DIR/skills.cache.yaml" \
  -accounts "$PROJECT_DIR/accounts.yaml" \
  -agents "$PROJECT_DIR/agents.yaml" \
  -roles "$PROJECT_DIR/roles.yaml" \
  -receipt-dir "$PROJECT_DIR/receipts" \
  -vault-config "$PROJECT_DIR/vault-config.json" \
  -vault-clone "$PROJECT_DIR/vault-clone" \
  "${NOTES_ARGS[@]}" \
  -approval-log "$PROJECT_DIR/approvals.jsonl" \
  -worktree-base-dir "$PROJECT_DIR/work" \
  -skills-dir "$PROJECT_DIR/skills" \
  -accounts-config-base-dir "$PROJECT_DIR/accounts" \
  -harness-dir "$PROJECT_DIR/harness" \
  -chat-journal \
  -attachments-dir "$PROJECT_DIR/attachments" \
  -secrets-dir "$PROJECT_DIR/.secrets" \
  -allowed-workdir-roots "$HOME/Documents,$HOME" \
  -allowed-origins none \
  -mcp-mediation-canary-agents '*' \
  >>"$LOG_DIR/stdout.log" 2>>"$LOG_DIR/stderr.log"
