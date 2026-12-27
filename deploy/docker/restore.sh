#!/usr/bin/env bash
# Restore a backup.sh archive into the data volumes.
#
#   ./restore.sh FILE.tar.gz [--yes] [--no-safety-backup] [--no-start]
#
# Order: verify the archive (hashes, SQLite integrity) without touching
# anything -> stop proxy/gateway/backend -> take a safety backup of what is
# there now (amadeus-prerestore-*) -> replace the data volumes' contents with
# the archive's (worktrees and the vault clone are not part of a backup and
# are left alone) -> start the stack again and wait for healthy.
#
# This REPLACES current data. Without --yes it asks you to type EVET.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROD="$HERE/prod.sh"

die() {
  echo "HATA: $*" >&2
  exit 1
}

file=""
yes=0
safety=1
start=1
for arg in "$@"; do
  case "$arg" in
    --yes) yes=1 ;;
    --no-safety-backup) safety=0 ;;
    --no-start) start=0 ;;
    -*) die "bilinmeyen seçenek: $arg" ;;
    *) [ -z "$file" ] || die "tek dosya verin"; file="$arg" ;;
  esac
done
[ -n "$file" ] || die "kullanım: restore.sh DOSYA.tar.gz [--yes] [--no-safety-backup] [--no-start]"

echo "1/5 Arşiv doğrulanıyor (hiçbir şey değişmez)..." >&2
"$HERE/backup.sh" --verify "$file"

if [ "$yes" != 1 ]; then
  echo >&2
  echo "Bu işlem şu an servislerin kullandığı verinin ÜZERİNE yazar." >&2
  read -r -p "Devam etmek için EVET yazın: " answer
  [ "$answer" = "EVET" ] || die "iptal edildi"
fi

echo "2/5 Servisler durduruluyor..." >&2
"$PROD" stop proxy gateway backend

if [ "$safety" = 1 ]; then
  echo "3/5 Mevcut verinin güvenlik yedeği alınıyor..." >&2
  AMADEUS_BACKUP_PREFIX=amadeus-prerestore AMADEUS_BACKUP_KEEP=3 "$HERE/backup.sh"
else
  echo "3/5 Güvenlik yedeği atlandı (--no-safety-backup)." >&2
fi

echo "4/5 Geri yükleniyor..." >&2
"$PROD" run --rm -T --no-deps volume-init >/dev/null
gzip -dc "$file" | "$PROD" run --rm -T --no-deps backup restore

if [ "$start" = 1 ]; then
  echo "5/5 Servisler başlatılıyor..." >&2
  "$PROD" up
else
  echo "5/5 Başlatma atlandı (--no-start). Hazır olunca: ./prod.sh up" >&2
fi
