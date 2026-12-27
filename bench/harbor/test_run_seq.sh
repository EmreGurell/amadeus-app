#!/bin/bash
# run_seq.sh testleri. Ağa, Docker'a ve gerçek harbor'a dokunmaz:
# dry-run planı sahte bir jobs/ ağacıyla, gerçek mod ise sahte bir `harbor`
# betiğiyle (NET_URLS boş, DOCKER=true) sınanır.
#
#   bench/harbor/test_run_seq.sh
set -u

HERE="$(cd "$(dirname "$0")" && pwd)"
RUN="$HERE/run_seq.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() {
  echo "FAIL $1"
  fails=$((fails + 1))
}
expect_line() { # ÇIKTI SATIR AÇIKLAMA
  if printf '%s\n' "$1" | grep -qxF -- "$2"; then pass "$3"; else
    fail "$3 (beklenen satır: '$2')"
    printf '%s\n' "$1" | sed 's/^/     | /'
  fi
}
expect_no_line() {
  if printf '%s\n' "$1" | grep -qF -- "$2"; then fail "$3 (olmamalıydı: '$2')"; else pass "$3"; fi
}

fake_trial() { # DİZİN GÖREV [exception_type]
  local d exc=null
  d="$(mktemp -d "$1/$2__XXXXXX" 2>/dev/null || { mkdir -p "$1" && mktemp -d "$1/$2__XXXXXX"; })"
  [ -n "${3:-}" ] && exc="{\"exception_type\": \"$3\"}"
  printf '{"task_name": "%s", "exception_info": %s}\n' "$2" "$exc" >"$d/result.json"
}

# Ortak ortam: her şey tmp içinde, gerçek anahtar dosyasına bakılmaz.
export JOBS_DIR="$TMP/jobs" LOG_DIR="$TMP/logs" JOB_PREFIX=t K=2 \
  AGENTS="amadeus claude-code" TASKS="t1 t2" \
  ANTHROPIC_API_KEY=test-not-a-key NET_URLS="" MIN_FREE_GB=0 RETRY_SLEEP=0 \
  DOCKER=true DISK_PATH="$TMP"

# ---------------------------------------------------------------- dry-run
fake_trial "$JOBS_DIR/t-amadeus" t1
fake_trial "$JOBS_DIR/t-amadeus" t1
fake_trial "$JOBS_DIR/t-claude-code" t1
# Başka bir görevin adı t1 ile başlasa da sayılmamalı.
fake_trial "$JOBS_DIR/t-claude-code" t1-extra

marker="$TMP/harbor-called"
HARBOR="$TMP/never-harbor"
printf '#!/bin/sh\ntouch %s\n' "$marker" >"$HARBOR"
chmod +x "$HARBOR"

out="$(HARBOR="$HARBOR" "$RUN" --dry-run)"
code=$?
[ "$code" -eq 0 ] && pass "dry-run sıfırla çıkar" || fail "dry-run çıkış kodu $code"
expect_line "$out" "atla t1 / amadeus (2/2 sonuç var)" "K'ya ulaşan atlanır"
expect_line "$out" "koş  t1 / claude-code #2/2" "eksik deneme kaldığı yerden"
expect_no_line "$out" "koş  t1 / claude-code #1/2" "var olan deneme tekrar koşulmaz"
expect_line "$out" "koş  t2 / amadeus #1/2" "hiç sonucu olmayan görev #1"
expect_line "$out" "koş  t2 / claude-code #2/2" "hiç sonucu olmayan görev #2"
expect_line "$out" "özet: 5 deneme koşacak, 1 (ajan, görev) atlanacak" "özet sayıları"
# Sıra: görev → ajan → deneme.
order="$(printf '%s\n' "$out" | grep -E '^(koş|atla)' | tr -s ' ' | cut -d' ' -f2,4 | tr '\n' ',')"
[ "$order" = "t1 amadeus,t1 claude-code,t2 amadeus,t2 amadeus,t2 claude-code,t2 claude-code," ] &&
  pass "sıra görev → ajan → deneme" || fail "sıra yanlış: $order"
[ ! -e "$marker" ] && pass "dry-run harbor çağırmaz" || fail "dry-run harbor çağırdı"
[ ! -e "$LOG_DIR" ] && pass "dry-run log/durum dosyası yazmaz" || fail "dry-run $LOG_DIR oluşturdu"

"$RUN" --bogus >/dev/null 2>&1
[ $? -eq 4 ] && pass "bilinmeyen argüman reddedilir" || fail "bilinmeyen argüman kabul edildi"
K=0 "$RUN" --dry-run >/dev/null 2>&1
[ $? -eq 4 ] && pass "K=0 reddedilir" || fail "K=0 kabul edildi"

for incompatible in claude-code terminus-2; do
  out="$(MODEL=openai/gpt-6-luna AGENTS="amadeus $incompatible" NET_URLS="" "$RUN" --dry-run 2>&1)"
  code=$?
  [ "$code" -eq 4 ] && pass "openai modeli $incompatible ile reddedilir" || fail "openai + $incompatible çıkış kodu $code"
  printf '%s\n' "$out" | grep -qF "bu ajan Anthropic API anahtarı ister" && pass "$incompatible için açık Anthropic anahtarı hatası" || fail "$incompatible hata mesajı açık değil"
done

# ------------------------------------------------- gerçek mod, sahte harbor
# Sahte harbor: -i görev, -o kök, --job-name ad; davranış görev adına göre:
#   ok-*     geçerli sonuç
#   flaky-*  ilk çağrıda RuntimeError, sonra geçerli
#   broken-* her zaman NetworkConnectionError
#   empty-*  hiç result.json yazmaz
FAKE="$TMP/fake-harbor"
cat >"$FAKE" <<'EOF'
#!/bin/bash
while [ $# -gt 0 ]; do
  case "$1" in
    -i) task="$2"; shift ;;
    -o) out="$2"; shift ;;
    --job-name) name="$2"; shift ;;
  esac
  shift
done
[ "${ANTHROPIC_API_KEY:-}" = test-not-a-key ] || { echo "anahtar ortamda yok" >&2; exit 9; }
calls="$out/../calls-$task"
n=$(( $(cat "$calls" 2>/dev/null || echo 0) + 1 )); echo "$n" >"$calls"
case "$task" in
  ok-*) exc=null ;;
  flaky-*) if [ "$n" -eq 1 ]; then exc='{"exception_type": "RuntimeError"}'; else exc=null; fi ;;
  broken-*) exc='{"exception_type": "NetworkConnectionError"}' ;;
  empty-*) exit 1 ;;
esac
d="$out/$name/${task}__$RANDOM$n"
mkdir -p "$d"
printf '{"task_name": "%s", "exception_info": %s}\n' "$task" "$exc" >"$d/result.json"
EOF
chmod +x "$FAKE"

# OpenAI/Amadeus path: no Anthropic key, Codex API + GHCR network probes only.
OPENAI_FAKE="$TMP/openai-fake-harbor"
cat >"$OPENAI_FAKE" <<'EOF'
#!/bin/bash
while [ $# -gt 0 ]; do
  case "$1" in
    -i) task="$2"; shift ;;
    -o) out="$2"; shift ;;
    -m) model="$2"; shift ;;
    --job-name) name="$2"; shift ;;
  esac
  shift
done
[ -z "${ANTHROPIC_API_KEY:-}" ] || { echo "Anthropic anahtarı beklenmiyordu" >&2; exit 9; }
[ "$model" = "openai/gpt-6-luna" ] || { echo "yanlış Harbor modeli" >&2; exit 10; }
d="$out/$name/${task}__openai"
mkdir -p "$d"
printf '{"task_name": "%s", "exception_info": null}\n' "$task" >"$d/result.json"
EOF
chmod +x "$OPENAI_FAKE"

OPENAI_BIN="$TMP/openai-bin"
mkdir -p "$OPENAI_BIN"
cat >"$OPENAI_BIN/curl" <<'EOF'
#!/bin/bash
last=""
for arg in "$@"; do last="$arg"; done
printf '%s\n' "$last" >>"$CURL_LOG"
EOF
chmod +x "$OPENAI_BIN/curl"

OPENAI_CURL_LOG="$TMP/openai-network-urls"
(
  unset ANTHROPIC_API_KEY NET_URLS CODEX_AUTH_FILE
  export ANTHROPIC_API_KEY_FILE="$TMP/missing-anthropic-key"
  export CURL_LOG="$OPENAI_CURL_LOG" PATH="$OPENAI_BIN:$PATH"
  export JOBS_DIR="$TMP/openai-jobs" LOG_DIR="$TMP/openai-logs" JOB_PREFIX=openai-check K=1
  export AGENTS=amadeus TASKS=codex-task MODEL=openai/gpt-6-luna MIN_FREE_GB=0 RETRY_SLEEP=0
  export DOCKER=true DISK_PATH="$TMP" HARBOR="$OPENAI_FAKE"
  "$RUN" >/dev/null 2>&1
)
code=$?
[ "$code" -eq 0 ] && pass "openai/ amadeus koşusu Anthropic anahtarı olmadan tamamlanır" || fail "openai koşusu çıkış kodu $code"
net_out="$(cat "$OPENAI_CURL_LOG" 2>/dev/null)"
expect_line "$net_out" "https://chatgpt.com/backend-api/codex/models" "openai yolu Codex modelleri uç noktasını yoklar"
expect_line "$net_out" "https://ghcr.io/v2/" "openai yolu GHCR'ı yoklar"
expect_no_line "$net_out" "https://api.anthropic.com/v1/models" "openai yolu Anthropic API'yi yoklamaz"
expect_no_line "$net_out" "https://downloads.claude.ai/" "openai yolu Claude indirmelerini yoklamaz"

export JOBS_DIR="$TMP/jobs2" LOG_DIR="$TMP/logs2" HARBOR="$FAKE" AGENTS="claude-code"

TASKS="ok-a flaky-b" "$RUN" >/dev/null 2>&1
code=$?
[ "$code" -eq 0 ] && pass "tam koşu sıfırla çıkar" || fail "tam koşu çıkış kodu $code"
[ "$(cat "$LOG_DIR/t.done" 2>/dev/null)" = done ] && pass "tam koşu done yazar" || fail "durum: $(cat "$LOG_DIR/t.done" 2>/dev/null)"
n=$(ls -d "$JOBS_DIR/t-claude-code/flaky-b__"* 2>/dev/null | wc -l | tr -d ' ')
[ "$n" -eq 2 ] && pass "altyapı hatası tekrar denenir, K sonuç toplanır" || fail "flaky-b sonuç sayısı $n"
n=$(ls -d "$JOBS_DIR/aborted-t/flaky-b__"* 2>/dev/null | wc -l | tr -d ' ')
[ "$n" -eq 1 ] && pass "altyapı hatalı deneme aborted-<önek>/ altına taşınır" || fail "aborted sayısı $n"

# Kaldığı yerden: aynı plan ikinci kez harbor çağırmaz.
before="$(cat "$JOBS_DIR/calls-ok-a")"
TASKS="ok-a flaky-b" "$RUN" >/dev/null 2>&1
[ "$(cat "$JOBS_DIR/calls-ok-a")" = "$before" ] && pass "tamamlanan plan yeniden koşulmaz" || fail "ok-a yeniden koşuldu"

TASKS="ok-a broken-c empty-d" "$RUN" >/dev/null 2>&1
code=$?
[ "$code" -ne 0 ] && pass "eksik koşu sıfır dışı çıkar ($code)" || fail "eksik koşu 0 ile çıktı"
[ "$(cat "$LOG_DIR/t.done")" = "incomplete:4" ] && pass "eksik koşu incomplete:4 yazar" || fail "durum: $(cat "$LOG_DIR/t.done")"
[ "$(cat "$JOBS_DIR/calls-broken-c")" -eq 3 ] && pass "deneme başına en çok 3 kez" || fail "broken-c çağrı sayısı $(cat "$JOBS_DIR/calls-broken-c")"
[ ! -e "$JOBS_DIR/t-claude-code/broken-c__"* ] 2>/dev/null && pass "altyapı hatası sonuç sayılmaz" || fail "broken-c sonuç dizinine girdi"

MIN_FREE_GB=999999999 TASKS="ok-z" "$RUN" >/dev/null 2>&1
code=$?
[ "$code" -eq 2 ] && pass "disk doluysa 2 ile durur" || fail "disk koruması çıkış kodu $code"
case "$(cat "$LOG_DIR/t.done")" in incomplete:*) pass "disk durması done yazmaz" ;; *) fail "disk durması: $(cat "$LOG_DIR/t.done")" ;; esac

if grep -rqF test-not-a-key "$LOG_DIR"; then fail "anahtar loga yazıldı"; else pass "anahtar loglarda yok"; fi

echo
if [ "$fails" -eq 0 ]; then
  echo "hepsi geçti"
else
  echo "$fails test kaldı"
  exit 1
fi
