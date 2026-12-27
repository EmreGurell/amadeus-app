#!/usr/bin/env bash
# Consistent backup of every Amadeus database and data file, safe while the
# stack is running.
#
#   ./backup.sh                 take a backup, verify it, rotate old ones
#   ./backup.sh --verify FILE   check an existing archive (no changes anywhere)
#
# What it does: the `backup` service (backend image, no network) snapshots every
# SQLite file (dashboard.db, chat-journal.db, history.db, ...) with SQLite's
# online backup API, checks each copy with PRAGMA integrity_check, records a
# SHA-256 for every file in the archive, and streams a tar to stdout. This
# script gzips it into AMADEUS_BACKUP_DIR (mode 600), re-reads the finished
# file through the same verifier, writes a .sha256 sidecar, and only then
# deletes backups beyond the newest AMADEUS_BACKUP_KEEP.
#
# The archive holds owner data, account logins and secrets in the clear: treat
# it like prod.env, and copy it off the host encrypted (see README.md).
#
# Env: AMADEUS_BACKUP_DIR (default ./backups), AMADEUS_BACKUP_KEEP (default 14),
# AMADEUS_BACKUP_PREFIX (default amadeus-backup); also read from prod.env.
# Cron: 17 3 * * *  /path/to/deploy/docker/backup.sh >>/var/log/amadeus-backup.log 2>&1
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENV_FILE="${AMADEUS_ENV_FILE:-$HERE/prod.env}"
PROD="$HERE/prod.sh"

die() {
  echo "HATA: $*" >&2
  exit 1
}

# Reads KEY from prod.env without sourcing it.
env_value() {
  [ -f "$ENV_FILE" ] || return 0
  local line
  line="$(grep -E "^$1=" "$ENV_FILE" | tail -n 1 || true)"
  line="${line#*=}"
  line="${line#\'}"
  line="${line%\'}"
  printf '%s' "$line"
}

sha256_of() {
  if command -v sha256sum >/dev/null; then
    sha256sum "$1" | cut -d' ' -f1
  else
    shasum -a 256 "$1" | cut -d' ' -f1
  fi
}

verify_file() {
  local file="$1"
  [ -f "$file" ] || die "dosya yok: $file"
  gzip -t "$file" || die "gzip bütünlüğü bozuk: $file"
  if [ -f "$file.sha256" ]; then
    [ "$(sha256_of "$file")" = "$(cut -d' ' -f1 "$file.sha256")" ] || die "SHA-256 yan dosyasıyla uyuşmuyor: $file"
    echo "SHA-256 yan dosyası tutuyor." >&2
  fi
  gzip -dc "$file" | "$PROD" run --rm -T --no-deps backup verify
}

if [ "${1:-}" = "--verify" ]; then
  [ -n "${2:-}" ] || die "kullanım: backup.sh --verify DOSYA"
  verify_file "$2"
  exit 0
fi
[ "$#" = 0 ] || die "kullanım: backup.sh [--verify DOSYA]"

dir="${AMADEUS_BACKUP_DIR:-$(env_value AMADEUS_BACKUP_DIR)}"
dir="${dir:-$HERE/backups}"
case "$dir" in /*) ;; *) dir="$HERE/$dir" ;; esac
keep="${AMADEUS_BACKUP_KEEP:-$(env_value AMADEUS_BACKUP_KEEP)}"
keep="${keep:-14}"
prefix="${AMADEUS_BACKUP_PREFIX:-amadeus-backup}"
case "$keep" in '' | *[!0-9]*) die "AMADEUS_BACKUP_KEEP sayı olmalı" ;; esac
[ "$keep" -ge 1 ] || die "AMADEUS_BACKUP_KEEP en az 1 olmalı"

umask 077
mkdir -p "$dir"
chmod 700 "$dir"
dir="$(cd "$dir" && pwd)"
stamp="$(date -u +%Y%m%d-%H%M%S)"
final="$dir/$prefix-$stamp.tar.gz"
partial="$final.partial"
trap 'rm -f "$partial"' EXIT

# Volumes that were just created are root-owned; hand them over first (no-op
# on a running install).
"$PROD" run --rm -T --no-deps volume-init >/dev/null

echo "Yedek alınıyor -> $final" >&2
"$PROD" run --rm -T --no-deps backup backup | gzip -c >"$partial"
verify_file "$partial"
mv "$partial" "$final"
sha256_of "$final" | awk -v f="$(basename "$final")" '{print $1 "  " f}' >"$final.sha256"
echo "Yedek hazır: $final ($(wc -c <"$final" | tr -d ' ') bayt)" >&2

# Rotation: keep the newest $keep of this prefix. Names sort by timestamp.
count=0
for f in $(ls -1 "$dir"/"$prefix"-*.tar.gz 2>/dev/null | sort -r); do
  count=$((count + 1))
  if [ "$count" -gt "$keep" ]; then
    rm -f "$f" "$f.sha256"
    echo "Eski yedek silindi: $(basename "$f")" >&2
  fi
done
