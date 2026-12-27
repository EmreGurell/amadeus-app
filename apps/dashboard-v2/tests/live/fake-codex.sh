#!/bin/sh
# Sahte Codex CLI (model yok): thread.started + metin + CODEX_HOME/generated_images altına geçerli bir PNG yazar;
# gateway'in rollout izleyicisi son taramada bunu gerçek `image_generation` olayına çevirir. Kip: /tmp/g1live/mode
# (image = görselli tur, diğerleri = yalnız metin).
cat >/dev/null &
MODE=$(cat /tmp/g1live/mode-codex 2>/dev/null || echo text)
TID="fake-thread-$$-$(date +%s)"
p() { printf '%s\n' "$1"; sleep 0.05; }
p '{"type":"thread.started","thread_id":"'$TID'"}'
p '{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"Görseli hazırlıyorum."}}'
if [ "$MODE" = image ] && [ -n "$CODEX_HOME" ]; then
  mkdir -p "$CODEX_HOME/generated_images/$TID"
  printf 'iVBORw0KGgoAAAANSUhEUgAAAAIAAAACCAIAAAD91JpzAAAAEElEQVR4nGP4z8AARAwQCgAf7gP9i18U1AAAAABJRU5ErkJggg==' | base64 -d > "$CODEX_HOME/generated_images/$TID/img-$$.png"
  sleep 0.3
fi
p '{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"Hazır."}}'
p '{"type":"turn.completed","usage":{"input_tokens":3,"output_tokens":4}}'
wait
