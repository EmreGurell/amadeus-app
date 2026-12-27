#!/bin/sh
# Sahte Claude CLI (model yok): stdin'i tüketir, betiklenmiş stream-json basar. Davranış /tmp/g1live/mode dosyasından
# (yoksa "tools"): tools = araçlı tur, notools = yalnız metin, ratelimit = oturum sınırı hatası (hesap bekleme
# durumuna girer), ratelimit-once = ilk çağrı sınır hatası, sonrası araçsız normal tur. Oturum kimliği tur başına benzersiz.
cat >/dev/null &
MODE=$(cat /tmp/g1live/mode 2>/dev/null || echo tools)
SID="fake-cli-$$-$(date +%s)"
p() { printf '%s\n' "$1"; sleep 0.05; }
RESULT='{"type":"result","subtype":"success","is_error":false,"session_id":"'$SID'","total_cost_usd":0.25,"usage":{"input_tokens":3,"output_tokens":4}}'
if [ "$MODE" = ratelimit ] || { [ "$MODE" = ratelimit-once ] && [ ! -f /tmp/g1live/ratelimit-used ]; }; then
  [ "$MODE" = ratelimit-once ] && touch /tmp/g1live/ratelimit-used
  echo "You've hit your session limit · resets 1am" >&2; exit 1
fi
p '{"type":"system","subtype":"init","session_id":"'$SID'"}'
if [ "$MODE" = notools ] || [ "$MODE" = ratelimit-once ]; then
  p '{"type":"assistant","message":{"content":[{"type":"text","text":"Araç yok."}]}}'
  p "$RESULT"; wait; exit 0
fi
p '{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"önce bakayım"}]}}'
p '{"type":"assistant","message":{"content":[{"type":"text","text":"Dosyalara bakıyorum."}]}}'
p '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"ls"}}]}}'
p '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu1","content":"a.txt\nb.txt"}]}}'
p '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tu2","name":"Bash","input":{"command":"false"}}]}}'
p '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu2","content":"hata","is_error":true}]}}'
p '{"type":"assistant","message":{"content":[{"type":"text","text":"Bitti."}]}}'
p "$RESULT"
wait
