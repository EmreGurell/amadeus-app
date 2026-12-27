#!/bin/bash
# The phone's way to this Mac: `tailscale serve` hands HTTPS requests from the
# owner's own Tailscale network to the local backend. Never `funnel`, which
# would open it to the internet.
#
#   phone-connection.sh on | off | status
#
# on writes the Mac's name to ~/.amadeus/phone-host, off removes it; the
# backend reads it when Amadeus starts.
set -euo pipefail

readonly PORT=443 BACKEND="http://127.0.0.1:3100"
readonly HOST_FILE="${HOME}/.amadeus/phone-host"
APP="${TAILSCALE_APP:-/Applications/Tailscale.app/Contents/MacOS/Tailscale}"

if TS="$(command -v tailscale)"; then :
elif [[ -x "$APP" ]]; then TS="$APP"; export TAILSCALE_BE_CLI=1
else echo "Tailscale kurulu değil." >&2; exit 2
fi

# The Mac's name in the network; fails when not signed in.
name() {
  "$TS" status --json | /usr/bin/python3 -I -c '
import json, re, sys
s = json.load(sys.stdin)
n = ((s.get("Self") or {}).get("DNSName") or "").rstrip(".").lower()
if s.get("BackendState") != "Running" or not re.fullmatch(r"[a-z0-9-]+(\.[a-z0-9-]+)*\.ts\.net", n):
    sys.exit(1)
print(n)'
}

# What port 443 of the network hands on now: none, ours or other.
served() {
  "$TS" serve status --json | /usr/bin/python3 -I -c '
import json, sys
s = json.loads(sys.stdin.read() or "{}") or {}
funnel = any(k.endswith(":443") and v for k, v in (s.get("AllowFunnel") or {}).items())
web = [v for k, v in (s.get("Web") or {}).items() if k.endswith(":443")]
proxies = [(p, h.get("Proxy")) for v in web for p, h in (v.get("Handlers") or {}).items()]
if funnel: print("funnel")
elif not proxies and "443" not in (s.get("TCP") or {}): print("none")
elif proxies == [("/", sys.argv[1])]: print("ours")
else: print("other")' "$BACKEND"
}

case "${1:-status}" in
  on)
    host="$(name)" || { echo "Tailscale açık değil ya da giriş yapılmamış." >&2; exit 3; }
    case "$(served)" in
      other) echo "Tailscale bu Mac'te 443'ü başka bir iş için kullanıyor; dokunulmadı." >&2; exit 4 ;;
      funnel) echo "Tailscale Funnel açık: adres bütün internete açılırdı. Önce kapatılmalı." >&2; exit 5 ;;
      none) "$TS" serve --bg --https="$PORT" "$BACKEND" </dev/null ;;
    esac
    [[ "$(served)" == ours ]] || { echo "Tailscale adresi açmadı." >&2; exit 6; }
    mkdir -p "$(dirname "$HOST_FILE")"
    ( umask 077; echo "$host" > "$HOST_FILE.new" ); mv -f "$HOST_FILE.new" "$HOST_FILE"
    echo "Hazır: https://$host (Amadeus yeniden açılınca geçerli)"
    ;;
  off)
    rm -f "$HOST_FILE"
    case "$(served)" in
      ours) "$TS" serve --https="$PORT" off ;;
      funnel) echo "Dikkat: Tailscale Funnel hâlâ açık; bunu bu betik açmadı ve kapatmadı." >&2; exit 5 ;;
    esac
    echo "Kapatıldı (Ayarlar'daki adres Amadeus yeniden açılınca gider)."
    ;;
  status)
    echo "ağ: $(name || echo 'bağlı değil')"
    echo "tünel: $(served)"
    if [[ -f "$HOST_FILE" ]]; then echo "dosya: var"; else echo "dosya: yok"; fi
    ;;
  *) echo "kullanım: $0 on|off|status" >&2; exit 64 ;;
esac
