#!/bin/sh
set -eu
cd "$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
APP_DIR=$(pwd)
if [ ! -f .env ]; then
    (umask 077; cp .env.example .env)
    echo 'Edit .env and set ADMIN_TOKEN, then run again.'
    exit 1
fi
while IFS= read -r line || [ -n "$line" ]; do
    line=$(printf '%s' "$line" | tr -d '\r')
    case "$line" in ADMIN_TOKEN=*|LISTEN_ADDR=*|TZ=*) export "$line" ;; esac
done < .env
case ${ADMIN_TOKEN:-} in ''|CHANGE_ME) echo 'Set ADMIN_TOKEN in .env' >&2; exit 1;; esac
export LISTEN_ADDR=${LISTEN_ADDR:-0.0.0.0:8080}
export TZ=${TZ:-Asia/Shanghai}
export DATABASE_PATH="$APP_DIR/data/droidcast.db"
export LD_LIBRARY_PATH="$APP_DIR/adb/lib${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
export ADB_PATH="$APP_DIR/adb/adb"
export SCRCPY_VERSION=$(cat scrcpy/version.txt)
export SCRCPY_SERVER_PATH="$APP_DIR/scrcpy/scrcpy-server-v$SCRCPY_VERSION"
mkdir -p data
test -f "$SCRCPY_SERVER_PATH"
"$ADB_PATH" version >/dev/null
exec "$APP_DIR/droidcast"
