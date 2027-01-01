#!/usr/bin/env bash
# Single entry point for the production compose (prod.compose.yml).
#
#   ./prod.sh init [--local | --domain D] [--username U] [--http-port N]
#                  [--https-port N]
#                  [--image-tag T] [--project P] [--force]
#                              write prod.env: owner, password hash, random
#                              tokens (password from a prompt, or stdin)
#   ./prod.sh hash            print a password hash (password read from stdin)
#   ./prod.sh preflight       check configuration and Docker without changes
#   ./prod.sh dokploy-env      the environment for Dokploy (pipe it to pbcopy)
#   ./prod.sh up               build and start, wait until healthy
#   ./prod.sh update           back up, rebuild from the current checkout, restart
#   ./prod.sh down             stop (data volumes stay; `down -v` deletes them!)
#   ./prod.sh <anything else>  passed to docker compose (ps, logs -f proxy, ...)
#
# Env: AMADEUS_ENV_FILE (default: prod.env next to this script). Passwords are
# only ever read from a terminal prompt or stdin, never from argv or a file,
# and are never printed.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$HERE/../.." && pwd)"
ENV_FILE="${AMADEUS_ENV_FILE:-$HERE/prod.env}"
case "$ENV_FILE" in /*) ;; *) ENV_FILE="$PWD/$ENV_FILE" ;; esac
# Compose interpolation and service env_file must refer to the same file.
export AMADEUS_ENV_FILE="$ENV_FILE"
# The compose project name is "amadeus-prod" unless prod.env sets
# COMPOSE_PROJECT_NAME (compose reads it from --env-file; init --project writes it).
INIT_IMAGE_TAG=""

compose() {
  docker compose --env-file "$ENV_FILE" -f "$HERE/prod.compose.yml" "$@"
}

die() {
  echo "HATA: $*" >&2
  exit 1
}

image_tag() {
  local tag=""
  if [ -f "$ENV_FILE" ]; then
    tag="$(grep -E '^AMADEUS_IMAGE_TAG=' "$ENV_FILE" | tail -n 1 | cut -d= -f2- | tr -d "'" || true)"
  fi
  echo "${tag:-${INIT_IMAGE_TAG:-prod}}"
}

# Builds the backend image directly (compose would need prod.env, which does
# not exist yet during init) under the tag the compose file uses.
build_backend_image() {
  docker build -q -t "amadeus-backend:$(image_tag)" "$REPO/apps/dashboard/backend" >/dev/null
}

# Reads a password on stdin, prints its hash. Never touches argv.
hash_from_stdin() {
  docker run --rm -i --network none --entrypoint node "amadeus-backend:$(image_tag)" dist/cli/hash-password
}

# set_var FILE KEY VALUE: replaces the "KEY=" line in FILE (no sed: values may
# hold $ and /).
set_var() {
  local file="$1" key="$2" value="$3" line found=0
  : >"$file.new"
  while IFS= read -r line || [ -n "$line" ]; do
    if [ "${line%%=*}" = "$key" ]; then
      printf "%s='%s'\n" "$key" "$value" >>"$file.new"
      found=1
    else
      printf '%s\n' "$line" >>"$file.new"
    fi
  done <"$file"
  [ "$found" = 1 ] || printf "%s='%s'\n" "$key" "$value" >>"$file.new"
  mv "$file.new" "$file"
}

random_token() {
  openssl rand -hex 32
}

cmd_init() {
  local local_mode=0 force=0 username="" domain="" http_port="8080" https_port="8443" project=""
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --local) local_mode=1 ;;
      --force) force=1 ;;
      --username) username="${2:-}"; shift ;;
      --domain) domain="${2:-}"; shift ;;
      --http-port) http_port="${2:-}"; shift ;;
      --https-port) https_port="${2:-}"; shift ;;
      --image-tag) INIT_IMAGE_TAG="${2:-}"; shift ;;
      --project) project="${2:-}"; shift ;;
      *) die "bilinmeyen seçenek: $1" ;;
    esac
    shift
  done
  if [ -e "$ENV_FILE" ] && [ "$force" != 1 ]; then
    die "$ENV_FILE zaten var. Üzerine yazmak için --force (sahip/parola/token yeniden üretilir)."
  fi
  command -v openssl >/dev/null || die "openssl gerekli (rastgele token için)"

  local password
  if [ -z "$username" ]; then
    [ -t 0 ] || die "kullanıcı adı için --username verin (stdin parola içindir)"
    read -r -p "Sahip kullanıcı adı: " username
  fi
  [ -n "$username" ] || die "kullanıcı adı boş olamaz"
  if [ "$local_mode" != 1 ] && [ -z "$domain" ]; then
    [ -t 0 ] || die "alan adı için --domain verin (ya da --local)"
    read -r -p "Alan adı (ör. amadeus.example.com): " domain
  fi
  if [ -t 0 ]; then
    local again
    read -r -s -p "Parola (en az 12 karakter): " password
    echo
    read -r -s -p "Parola (tekrar): " again
    echo
    [ "$password" = "$again" ] || die "parolalar uyuşmuyor"
  else
    IFS= read -r password || true
  fi

  echo "Backend imajı derleniyor (hash aracı onun içinde)..." >&2
  build_backend_image
  local hash
  hash="$(printf '%s' "$password" | hash_from_stdin)" || die "parola hash'lenemedi (en az 12 karakter olmalı)"
  password=""

  (
    umask 077
    cp "$HERE/prod.env.example" "$ENV_FILE"
    set_var "$ENV_FILE" AMADEUS_OWNER_USERNAME "$username"
    set_var "$ENV_FILE" AMADEUS_OWNER_PASSWORD_HASH "$hash"
    set_var "$ENV_FILE" AMADEUS_GATEWAY_TOKEN "$(random_token)"
    set_var "$ENV_FILE" AMADEUS_TASKS_TOKEN "$(random_token)"
    [ -z "$INIT_IMAGE_TAG" ] || set_var "$ENV_FILE" AMADEUS_IMAGE_TAG "$INIT_IMAGE_TAG"
    [ -z "$project" ] || set_var "$ENV_FILE" COMPOSE_PROJECT_NAME "$project"
    if [ "$local_mode" = 1 ]; then
      set_var "$ENV_FILE" AMADEUS_PUBLIC_HOSTS localhost
      set_var "$ENV_FILE" AMADEUS_SITE_ADDRESS http://localhost
      set_var "$ENV_FILE" AMADEUS_HTTP_BIND 127.0.0.1
      set_var "$ENV_FILE" AMADEUS_HTTP_PORT "$http_port"
      set_var "$ENV_FILE" AMADEUS_HTTPS_PORT "$https_port"
    else
      set_var "$ENV_FILE" AMADEUS_PUBLIC_HOSTS "$domain"
      set_var "$ENV_FILE" AMADEUS_SITE_ADDRESS "$domain"
    fi
  )
  chmod 600 "$ENV_FILE"
  echo "Yazıldı: $ENV_FILE (mod 600). Sırları kimseyle paylaşmayın, commit'lemeyin." >&2
  echo "Sıradaki: ./prod.sh up" >&2
}

# Read a value from the rendered Compose service environment, without
# evaluating dotenv text as shell code or printing the rendered output.
service_env_value() {
  printf '%s\n' "$compose_rendered" | awk -v service="$1" -v key="$2" '
    /^services:$/ { services=1; next }
    services && /^  [^ ]/ { selected=($0 == "  " service ":"); inenv=0; next }
    selected && /^    environment:$/ { inenv=1; next }
    selected && /^    [^ ]/ { inenv=0 }
    selected && inenv && !found && index($0, "      " key ":") == 1 {
      value=substr($0, length(key) + 8); sub(/^[[:space:]]+/, "", value); print value; found=1
    }
  '
}

preflight() {
  [ -f "$ENV_FILE" ] || die "üretim ortam dosyası yok; önce ./prod.sh init"
  command -v docker >/dev/null 2>&1 || die "Docker CLI bulunamadı"
  docker info >/dev/null 2>&1 || die "Docker daemon erişilemiyor"
  docker compose version >/dev/null 2>&1 || die "Docker Compose kullanılamıyor"
  # Compose expands dotenv syntax. Keep both output and errors in memory or
  # discarded: the resolved environment may contain secrets.
  compose config --quiet >/dev/null 2>&1 || die "Compose yapılandırması geçersiz"
  local key value service compose_environment compose_rendered
  compose_rendered="$(compose config 2>/dev/null)" || die "Compose servis ortamı okunamadı"
  compose_environment="$(compose config --environment 2>/dev/null)" || die "Compose ortamı okunamadı"
  for service in backend gateway; do
    for key in AMADEUS_OWNER_USERNAME AMADEUS_OWNER_PASSWORD_HASH AMADEUS_GATEWAY_TOKEN AMADEUS_TASKS_TOKEN; do
      value="$(service_env_value "$service" "$key")"
      case "$value" in ''|'""'|"''"|null) die "$service: $key boş veya eksik" ;; esac
    done
  done
  # Existing stack ports may legitimately be occupied during an update, so
  # report listeners as a warning and leave the decision to the operator.
  if command -v lsof >/dev/null 2>&1; then
    local port fallback value
    for key in AMADEUS_HTTP_PORT AMADEUS_HTTPS_PORT; do
      [ "$key" = AMADEUS_HTTP_PORT ] && fallback=80 || fallback=443
      value="$(printf '%s\n' "$compose_environment" | awk -v key="$key" '!found && index($0, key "=") == 1 { print substr($0, length(key) + 2); found=1 }')"
      port="${value:-$fallback}"
      case "$port" in ''|*[!0-9]*) die "$key geçerli bir port değil" ;; esac
      [ "$port" -ge 1 ] && [ "$port" -le 65535 ] || die "$key geçerli bir port değil"
      if lsof -nP -iTCP:"$port" -sTCP:LISTEN >/dev/null 2>&1; then
        echo "Uyarı: TCP port $port dinleniyor; mevcut stack'e ait olduğunu kontrol edin." >&2
      fi
    done
  else
    echo "Uyarı: lsof bulunamadı; port dinleyicileri kontrol edilmedi." >&2
  fi
  echo "Ön kontrol başarılı: ortam dosyası, Docker ve Compose yapılandırması."
}

case "${1:-}" in
  init)
    shift
    cmd_init "$@"
    ;;
  hash)
    build_backend_image
    hash_from_stdin
    ;;
  dokploy-env)
    # prod.env as Dokploy's environment box takes it. Holds secrets: pipe it to
    # the clipboard (pbcopy), do not print it.
    [ -f "$ENV_FILE" ] || die "$ENV_FILE yok. Önce ./prod.sh init"
    [ ! -t 1 ] || die "sır içerir, ekrana yazılmaz: ./prod.sh dokploy-env | pbcopy"
    echo "AMADEUS_ENV_FILE=.env"
    grep -E '^[A-Z_]+=.' "$ENV_FILE" | grep -vE '^(AMADEUS_(ENV_FILE|HTTP_BIND|HTTP_PORT|HTTPS_PORT|BACKUP_DIR|BACKUP_KEEP)|COMPOSE_)'
    ;;
  preflight)
    preflight
    ;;
  up)
    preflight
    compose up -d --build --wait --remove-orphans
    compose ps
    ;;
  update)
    preflight
    "$HERE/backup.sh"
    compose up -d --build --wait --remove-orphans
    compose ps
    ;;
  down)
    shift
    compose down "$@"
    ;;
  "" | -h | --help | help)
    sed -n '2,20p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
    ;;
  *)
    [ -f "$ENV_FILE" ] || die "$ENV_FILE yok. Önce ./prod.sh init"
    compose "$@"
    ;;
esac
