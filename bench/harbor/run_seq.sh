#!/bin/bash
# Sıralı Harbor koşucusu: görev → ajan → deneme, aynı anda tek deneme.
#
# Kaldığı yerden sürer: bir (ajan, görev) için JOBS_DIR/<JOB_PREFIX>-<ajan>/ altında
# K geçerli sonuç varsa atlanır. Her denemeden önce boş disk ve ağ kontrol edilir.
# Sonucu olmayan ya da altyapı hatalı deneme JOBS_DIR/aborted-<JOB_PREFIX>/ altına
# taşınır ve deneme başına en çok 3 kez tekrarlanır. Eksik koşu hiçbir koşulda
# "done" diye işaretlenmez.
#
# Kullanım (repo kökünden ya da herhangi bir yerden):
#   bench/harbor/run_seq.sh            # koş
#   bench/harbor/run_seq.sh --dry-run  # hiçbir şey çalıştırmadan planı yazdır
#
# Ayarlar ortam değişkeniyle (hepsinin varsayılanı var, README'ye bak):
#   MODEL DATASET AGENTS TASKS K JOB_PREFIX MIN_FREE_GB LOG_DIR
#   ANTHROPIC_API_KEY / ANTHROPIC_API_KEY_FILE / CODEX_AUTH_FILE
# Test ve özel ortamlar için: JOBS_DIR HARBOR DOCKER DISK_PATH NET_URLS RETRY_SLEEP
#   IMAGE_TEMPLATE
#
# Çıkış kodu: 0 = bütün denemeler tamam; 1 = eksik var; 2 = disk doldu;
# 3 = ağ 1 saattir yok; 4 = kullanım/ayar hatası. Durum dosyası
# LOG_DIR/<JOB_PREFIX>.done: "done" ya da "incomplete:<eksik deneme sayısı>".
#
# bash 3.2 uyumlu (macOS /bin/bash): mapfile ve ilişkisel dizi yok.

set -u
set -o pipefail

DRY_RUN=0
for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=1 ;;
    -h | --help)
      sed -n '2,25p' "$0"
      exit 0
      ;;
    *)
      echo "bilinmeyen argüman: $arg (yalnız --dry-run)" >&2
      exit 4
      ;;
  esac
done

ROOT="$(cd "$(dirname "$0")/../.." && pwd)" || exit 4
cd "$ROOT" || exit 4

MODEL="${MODEL:-anthropic/claude-haiku-5-5}"
DATASET="${DATASET:-terminal-bench-sample@2.0}"
AGENTS="${AGENTS:-amadeus claude-code terminus-2}"
TASKS="${TASKS:-regex-log sqlite-with-gcov polyglot-c-py chess-best-move fix-code-vulnerability log-summary-date-ranges configure-git-webserver build-cython-ext qemu-startup qemu-alpine-ssh}"
K="${K:-3}"
JOB_PREFIX="${JOB_PREFIX:-k3-haiku}"
MIN_FREE_GB="${MIN_FREE_GB:-15}"
LOG_DIR="${LOG_DIR:-.context/bench-logs}"
JOBS_DIR="${JOBS_DIR:-jobs}"
HARBOR="${HARBOR:-harbor}"
DOCKER="${DOCKER:-docker}"
RETRY_SLEEP="${RETRY_SLEEP:-60}"
case "$MODEL" in
  openai/*)
    OPENAI_MODEL=1
    NET_URLS="${NET_URLS-https://chatgpt.com/backend-api/codex/models https://ghcr.io/v2/}"
    ;;
  *)
    OPENAI_MODEL=0
    NET_URLS="${NET_URLS-https://api.anthropic.com/v1/models https://ghcr.io/v2/ https://downloads.claude.ai/}"
    ;;
esac
IMAGE_TEMPLATE="${IMAGE_TEMPLATE:-ghcr.io/laude-institute/terminal-bench/{task}:2.0}"
if [ -z "${DISK_PATH:-}" ]; then
  if [ -d /System/Volumes/Data ]; then DISK_PATH=/System/Volumes/Data; else DISK_PATH=.; fi
fi

MAX_TRIES=3
NET_WAIT_SEC=30
NET_WAIT_MAX=120 # x 30 sn = 1 saat

read -r -a AGENT_LIST <<<"$AGENTS"
read -r -a TASK_LIST <<<"$TASKS"
if [ "${#AGENT_LIST[@]}" -eq 0 ] || [ "${#TASK_LIST[@]}" -eq 0 ]; then
  echo "AGENTS ve TASKS boş olamaz" >&2
  exit 4
fi
case "$K" in
  '' | *[!0-9]* | 0)
    echo "K pozitif tam sayı olmalı: $K" >&2
    exit 4
    ;;
esac
case "$JOB_PREFIX" in
  '' | */* | *' '*)
    echo "JOB_PREFIX boş olamaz, / ya da boşluk içeremez: $JOB_PREFIX" >&2
    exit 4
    ;;
esac

case "$JOB_PREFIX" in
  *..*)
    echo "JOB_PREFIX .. içeremez: $JOB_PREFIX" >&2
    exit 4
    ;;
esac
# Ajan ve görev adları dizin yoluna girer (rm -rf dahil); yalnız güvenli karakterler.
for name in $AGENTS $TASKS; do
  case "$name" in
    *[!A-Za-z0-9._:-]* | *..* | .*)
      echo "geçersiz ajan/görev adı: $name" >&2
      exit 4
      ;;
  esac
done

if [ "$OPENAI_MODEL" -eq 1 ]; then
  for agent in "${AGENT_LIST[@]}"; do
    case "$agent" in
      claude-code | terminus-2)
        echo "openai modeli $agent ile kullanılamaz; bu ajan Anthropic API anahtarı ister (AGENTS=amadeus kullanın)" >&2
        exit 4
        ;;
    esac
  done
fi

STAGE_ROOT="$JOBS_DIR/_seq-$JOB_PREFIX"
ABORTED_DIR="$JOBS_DIR/aborted-$JOB_PREFIX"
SEQ_LOG="$LOG_DIR/$JOB_PREFIX-seq.log"
STATUS_FILE="$LOG_DIR/$JOB_PREFIX.done"

log() {
  local line
  line="$(date +%T) $*"
  echo "$line"
  [ "$DRY_RUN" -eq 1 ] || echo "$line" >>"$SEQ_LOG"
}

result_dir() { echo "$JOBS_DIR/$JOB_PREFIX-$1"; }

# count_results AJAN GÖREV: o ajanın sonuç dizinindeki geçerli deneme sayısı.
# Görev adlarında "__" geçmez, yani "qemu-startup__*" başka görevi yakalamaz.
count_results() {
  local n=0 f
  for f in "$(result_dir "$1")/$2__"*/result.json; do
    [ -e "$f" ] && n=$((n + 1))
  done
  echo "$n"
}

# remaining: bütün plan için K'ya ulaşmamış deneme sayısı.
remaining() {
  local total=0 t a have
  for t in "${TASK_LIST[@]}"; do
    for a in "${AGENT_LIST[@]}"; do
      have="$(count_results "$a" "$t")"
      [ "$have" -lt "$K" ] && total=$((total + K - have))
    done
  done
  echo "$total"
}

# finish: durum dosyasını gerçek sayıma göre yazar. "done" yalnız eksik 0 iken.
finish() {
  local code="$1" reason="$2" left
  left="$(remaining)"
  if [ "$left" -eq 0 ]; then
    echo done >"$STATUS_FILE"
    log "bitti: bütün denemeler tamam"
    exit 0
  fi
  echo "incomplete:$left" >"$STATUS_FILE"
  log "EKSİK: $left deneme ($reason)"
  [ "$code" -eq 0 ] && code=1
  exit "$code"
}

free_gb() {
  df -Pk "$DISK_PATH" | awk 'NR==2 { printf "%d", $4 / 1048576 }'
}

net_ok() {
  local url
  for url in $NET_URLS; do
    curl -s -o /dev/null -m 10 "$url" || return 1
  done
  return 0
}

# infra_fail DİZİN: report.py ile aynı kural (is_infra). Ağ / çalışma zamanı
# hatası her zaman; başka bir hata yalnız ajan hiç çalışmadıysa altyapı hatasıdır.
# report.py beklenmedik biçimde çökerse de (çıkış 0/1 dışı) altyapı hatası sayılır:
# şüpheli sonuç K'ya girmez.
infra_fail() {
  python3 -I "$ROOT/bench/harbor/report.py" --is-infra "$1"
  [ "$?" -ne 1 ]
}

has_result() {
  local f
  for f in "$1"/*__*/result.json; do
    [ -e "$f" ] && return 0
  done
  return 1
}

move_trials() {
  local src="$1" dest="$2" d
  mkdir -p "$dest"
  for d in "$src"/*__*/; do
    [ -d "$d" ] && mv "$d" "$dest/"
  done
}

agent_spec() {
  if [ "$1" = amadeus ]; then echo "amadeus_agent:AmadeusAgent"; else echo "$1"; fi
}

load_api_key() {
  [ -n "${ANTHROPIC_API_KEY:-}" ] && return 0
  local f="${ANTHROPIC_API_KEY_FILE:-$HOME/.amadeus/secrets/anthropic-bench}"
  if [ ! -r "$f" ]; then
    echo "ANTHROPIC_API_KEY yok ve anahtar dosyası okunamıyor: $f" >&2
    exit 4
  fi
  ANTHROPIC_API_KEY="$(cat "$f")"
  export ANTHROPIC_API_KEY
}

# run_trial AJAN GÖREV NO: bir denemeyi en çok MAX_TRIES kez koşar.
# 0 = geçerli sonuç taşındı; 1 = denemeler tükendi.
run_trial() {
  local a="$1" t="$2" n="$3" try free w job stage spec
  job="$a--$t--$n"
  stage="$STAGE_ROOT/$job"
  spec="$(agent_spec "$a")"
  for try in $(seq 1 "$MAX_TRIES"); do
    free="$(free_gb)"
    if [ -z "$free" ] || [ "$free" -lt "$MIN_FREE_GB" ]; then
      log "DUR: boş alan ${free:-?}GB < ${MIN_FREE_GB}GB ($t / $a #$n)"
      finish 2 low-disk
    fi
    w=0
    until net_ok; do
      w=$((w + 1))
      if [ "$w" -gt "$NET_WAIT_MAX" ]; then
        log "DUR: ağ 1 saattir yok ($t / $a #$n)"
        finish 3 no-network
      fi
      sleep "$NET_WAIT_SEC"
    done

    log "başla $t / $a #$n/$K deneme=$try (boş ${free}GB)"
    rm -rf "$stage"
    if [ "$a" = amadeus ]; then
      PYTHONPATH=bench/harbor "$HARBOR" run -d "$DATASET" -i "$t" -a "$spec" -m "$MODEL" -n 1 \
        -o "$STAGE_ROOT" --job-name "$job" >"$LOG_DIR/$JOB_PREFIX-$job-try$try.log" 2>&1
    else
      env -u PYTHONPATH "$HARBOR" run -d "$DATASET" -i "$t" -a "$spec" -m "$MODEL" -n 1 \
        -o "$STAGE_ROOT" --job-name "$job" >"$LOG_DIR/$JOB_PREFIX-$job-try$try.log" 2>&1
    fi

    if has_result "$stage" && ! infra_fail "$stage"; then
      move_trials "$stage" "$(result_dir "$a")"
      log "tamam $t / $a #$n"
      return 0
    fi
    log "ALTYAPI-HATASI $t / $a #$n deneme=$try"
    move_trials "$stage" "$ABORTED_DIR"
    sleep "$RETRY_SLEEP"
  done
  return 1
}

# ----------------------------------------------------------------------

if [ "$DRY_RUN" -eq 1 ]; then
  echo "plan: model=$MODEL veri=$DATASET K=$K önek=$JOB_PREFIX jobs=$JOBS_DIR"
  runs=0
  skips=0
  for t in "${TASK_LIST[@]}"; do
    for a in "${AGENT_LIST[@]}"; do
      have="$(count_results "$a" "$t")"
      if [ "$have" -ge "$K" ]; then
        echo "atla $t / $a ($have/$K sonuç var)"
        skips=$((skips + 1))
        continue
      fi
      n=$((have + 1))
      while [ "$n" -le "$K" ]; do
        echo "koş  $t / $a #$n/$K"
        runs=$((runs + 1))
        n=$((n + 1))
      done
    done
  done
  echo "özet: $runs deneme koşacak, $skips (ajan, görev) atlanacak"
  exit 0
fi

mkdir -p "$LOG_DIR" "$STAGE_ROOT" || exit 4
rm -f "$STATUS_FILE"
trap 'finish 130 kesildi' INT TERM
if [ "$OPENAI_MODEL" -eq 0 ]; then
  load_api_key
fi
log "koşu başladı: model=$MODEL veri=$DATASET K=$K önek=$JOB_PREFIX"

for t in "${TASK_LIST[@]}"; do
  for a in "${AGENT_LIST[@]}"; do
    have="$(count_results "$a" "$t")"
    while [ "$have" -lt "$K" ]; do
      if ! run_trial "$a" "$t" "$((have + 1))"; then
        log "VAZGEÇ $t / $a: #$((have + 1)) $MAX_TRIES denemede sonuç vermedi"
        break
      fi
      now="$(count_results "$a" "$t")"
      if [ "$now" -le "$have" ]; then
        # Taşınan deneme bu görevin adını taşımıyorsa sayı artmaz; döngüye girme.
        log "VAZGEÇ $t / $a: sonuç taşındı ama sayılmadı ($(result_dir "$a"))"
        break
      fi
      have="$now"
    done
  done

  complete=1
  for a in "${AGENT_LIST[@]}"; do
    [ "$(count_results "$a" "$t")" -ge "$K" ] || complete=0
  done
  if [ "$complete" -eq 1 ]; then
    "$DOCKER" rmi "${IMAGE_TEMPLATE//\{task\}/$t}" >/dev/null 2>&1
  fi
done

finish 1 "sonuç vermeyen denemeler var"
