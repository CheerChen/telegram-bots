#!/bin/bash
# Dump default and live settings of Emby and Jellyfin as one JSON object.
# Runs on the Pi: `EMBY_TOKEN=… JF_TOKEN=… bash probe-defaults.sh > dump.json`
# (tokens: API keys of the production servers). Starts throwaway containers
# from the production image ids with config on tmpfs, completes the wizard
# with one admin, reads defaults, then removes them. Writes nothing to the
# host filesystem; progress goes to stderr.
set -euo pipefail
: "${EMBY_TOKEN:?}" "${JF_TOKEN:?}"

EMBY_IMG=$(docker inspect -f '{{.Image}}' emby)
JF_IMG=$(docker inspect -f '{{.Image}}' jellyfin)

cleanup() { docker rm -f sl-emby sl-jf >/dev/null 2>&1 || true; }
trap cleanup EXIT
cleanup

docker run -d --name sl-emby --tmpfs /config:uid=1000,gid=1000 \
  -e UID=1000 -e GID=1000 -p 127.0.0.1:18096:8096 "$EMBY_IMG" >/dev/null
docker run -d --name sl-jf --tmpfs /config --tmpfs /cache \
  -p 127.0.0.1:18097:8096 "$JF_IMG" >/dev/null

wait_up() { # url
  for _ in $(seq 1 90); do
    curl -fs -m 3 -o /dev/null "$1" && return 0; sleep 2
  done
  echo "timeout waiting for $1" >&2; return 1
}
wait_up http://127.0.0.1:18096/System/Info/Public
# Not /health: during startup migrations Jellyfin answers it from a temporary
# setup server that then resets connections.
wait_up http://127.0.0.1:18097/System/Info/Public
sleep 5
echo "both throwaway servers up" >&2

AUTH='MediaBrowser Client="settings-lock", Device="probe", DeviceId="settings-lock-probe", Version="0.1"'
PW='probe-only-pass'

# --- Emby wizard ---
E=http://127.0.0.1:18096
curl -fs -m 10 "$E/Startup/User" >/dev/null || true
curl -fs -m 10 -X POST -H 'Content-Type: application/json' \
  -d "{\"Name\":\"probe\",\"Password\":\"$PW\"}" "$E/Startup/User" >/dev/null
curl -fs -m 10 -X POST "$E/Startup/Complete" >/dev/null
E_TOK=$(curl -fs -m 10 -X POST -H "X-Emby-Authorization: $AUTH" -H 'Content-Type: application/json' \
  -d "{\"Username\":\"probe\",\"Pw\":\"$PW\"}" "$E/Users/AuthenticateByName" | python3 -c 'import sys,json;print(json.load(sys.stdin)["AccessToken"])')
echo "emby wizard done" >&2

# --- Jellyfin wizard ---
J=http://127.0.0.1:18097
curl -fs -m 10 "$J/Startup/User" >/dev/null || true
curl -fs -m 10 -X POST -H 'Content-Type: application/json' \
  -d "{\"Name\":\"probe\",\"Password\":\"$PW\"}" "$J/Startup/User" >/dev/null
curl -fs -m 10 -X POST "$J/Startup/Complete" >/dev/null
J_TOK=$(curl -fs -m 10 -X POST -H "Authorization: $AUTH" -H 'Content-Type: application/json' \
  -d "{\"Username\":\"probe\",\"Pw\":\"$PW\"}" "$J/Users/AuthenticateByName" | python3 -c 'import sys,json;print(json.load(sys.stdin)["AccessToken"])')
echo "jellyfin wizard done" >&2

eget() { curl -fs -m 15 -H "X-Emby-Token: $2" "$1$3"; }
jget() { curl -fs -m 15 -H "Authorization: MediaBrowser Token=\"$2\"" "$1$3"; }

dump() { # getter base token
  local g=$1 b=$2 t=$3
  local users; users=$($g "$b" "$t" /Users)
  python3 - "$($g "$b" "$t" /System/Info)" "$($g "$b" "$t" /System/Configuration)" \
    "$users" "$($g "$b" "$t" /ScheduledTasks)" <<'PY'
import sys, json
info, conf, users, tasks = (json.loads(a) for a in sys.argv[1:5])
print(json.dumps({
  "version": info.get("Version"),
  "system": conf,
  "users": [{"Id": u["Id"], "Name": u["Name"], "Policy": u.get("Policy", {})} for u in users],
  "tasks": {t.get("Key") or t["Name"]: {"Name": t["Name"], "Triggers": t.get("Triggers", [])} for t in tasks},
}))
PY
}

python3 - "$(dump eget $E "$E_TOK")" "$(dump eget http://192.168.0.241:8096 "$EMBY_TOKEN")" \
          "$(dump jget $J "$J_TOK")" "$(dump jget http://192.168.0.242:8096 "$JF_TOKEN")" <<'PY'
import sys, json
d = [json.loads(a) for a in sys.argv[1:5]]
print(json.dumps({"emby": {"default": d[0], "prod": d[1]},
                  "jellyfin": {"default": d[2], "prod": d[3]}}))
PY
