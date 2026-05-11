#!/usr/bin/env bash
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
TUN=utun9
FRAME_PORT=7777
STATS_PORT=9999
SOCKS_PORT=1080

cleanup() {
    echo ">> teardown"
    sudo pkill -f hev-socks5-tunnel || true
    pkill -f tether-shim || true
    adb shell pkill tether-server 2>/dev/null || true
    adb forward --remove tcp:${FRAME_PORT} 2>/dev/null || true
    adb forward --remove tcp:${STATS_PORT} 2>/dev/null || true
    sudo route -n delete -net 0.0.0.0/1 -interface ${TUN} 2>/dev/null || true
    sudo route -n delete -net 128.0.0.0/1 -interface ${TUN} 2>/dev/null || true
}
trap cleanup EXIT INT TERM

echo ">> push tether-server to phone"
adb push "${DIR}/tether-server" /data/local/tmp/tether-server
adb shell chmod 755 /data/local/tmp/tether-server

echo ">> start tether-server on phone"
adb shell "cd /data/local/tmp && ./tether-server >tether.log 2>&1 &"
sleep 1

echo ">> adb forward"
adb forward tcp:${FRAME_PORT} tcp:${FRAME_PORT}
adb forward tcp:${STATS_PORT} tcp:${STATS_PORT}

echo ">> start mac-shim (SOCKS5 -> frame proto)"
"${DIR}/tether-shim" -listen 127.0.0.1:${SOCKS_PORT} -phone 127.0.0.1:${FRAME_PORT} &
sleep 0.5

echo ">> start tun2socks"
sudo hev-socks5-tunnel "${DIR}/hev-config.yaml" &
sleep 1

echo ">> route default through ${TUN}"
sudo route -n add -net 0.0.0.0/1 -interface ${TUN}
sudo route -n add -net 128.0.0.0/1 -interface ${TUN}

echo ">> ready. stats: curl http://localhost:${STATS_PORT}/summary | jq"
echo "   ctrl-c to stop"
wait
