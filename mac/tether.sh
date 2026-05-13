#!/usr/bin/env bash
set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
TUN=utun9
FRAME_PORT=7777
STATS_PORT=9999
SOCKS_PORT=1080
TUN2SOCKS="${TUN2SOCKS:-$HOME/go/bin/tun2socks}"

# Networks routed via the existing default interface (NOT through phone):
EXEMPT_NETS=(
    127.0.0.0/8
    10.0.0.0/8
    172.16.0.0/12
    192.168.0.0/16
    169.254.0.0/16
    100.64.0.0/10
    224.0.0.0/4
)

SHIM_PID=""
TUN_PID=""

SHUTTING_DOWN=0

cleanup() {
    echo ""
    echo ">> teardown"
    [ -n "${SHIM_PID}" ] && kill "${SHIM_PID}" 2>/dev/null || true
    [ -n "${TUN_PID}"  ] && sudo kill "${TUN_PID}"  2>/dev/null || true
    sudo pkill -f "tun2socks .*${TUN}" 2>/dev/null || true
    pkill -f tether-shim 2>/dev/null || true
    adb shell pkill tether-server 2>/dev/null || true
    adb forward --remove tcp:${FRAME_PORT} 2>/dev/null || true
    adb forward --remove tcp:${STATS_PORT} 2>/dev/null || true
    sudo route -n delete -net 0.0.0.0/1 -interface ${TUN} 2>/dev/null || true
    sudo route -n delete -net 128.0.0.0/1 -interface ${TUN} 2>/dev/null || true
    for net in "${EXEMPT_NETS[@]}"; do
        sudo route -n delete -net "${net}" >/dev/null 2>&1 || true
    done
}

on_signal() {
    SHUTTING_DOWN=1
    trap - EXIT       # don't double-fire cleanup
    cleanup
    exit 130
}

trap cleanup EXIT
trap on_signal INT TERM

[ -x "${TUN2SOCKS}" ] || { echo "tun2socks not found at ${TUN2SOCKS}"; exit 1; }

push_and_restart_server() {
    # Always push fresh binary and restart, killing any prior instance.
    # Use this on initial startup and any time the local binary may have changed.
    echo ">> kill any existing tether-server on phone"
    adb shell pkill tether-server 2>/dev/null || true
    sleep 0.3
    echo ">> push tether-server to phone"
    adb push "${DIR}/tether-server" /data/local/tmp/tether-server
    adb shell chmod 755 /data/local/tmp/tether-server
    echo ">> start tether-server on phone"
    adb shell "nohup /data/local/tmp/tether-server >/data/local/tmp/tether.log 2>&1 &"
    sleep 1
}

ensure_phone_running() {
    # Used during supervisor reattach. Don't push (server typically survives
    # USB unplug via nohup). Only start if the process actually died.
    if ! adb shell pgrep tether-server >/dev/null 2>&1; then
        echo ">> tether-server not running, starting it"
        push_and_restart_server
    else
        echo ">> tether-server still running on phone"
    fi
}

setup_forwards() {
    adb forward tcp:${FRAME_PORT} tcp:${FRAME_PORT} >/dev/null
    adb forward tcp:${STATS_PORT} tcp:${STATS_PORT} >/dev/null
}

DEFIF="$(route -n get default | awk '/interface:/ {print $2}')"
echo ">> default iface: ${DEFIF}"

# --- one-time tun setup (survives phone reconnects) ---
echo ">> waiting for phone (adb)"
adb wait-for-device
push_and_restart_server
setup_forwards

echo ">> start mac-shim (initial)"
"${DIR}/tether-shim" -listen 127.0.0.1:${SOCKS_PORT} -phone 127.0.0.1:${FRAME_PORT} >/tmp/tether-shim.log 2>&1 &
SHIM_PID=$!
sleep 0.5

echo ">> start tun2socks (creates ${TUN}, forwards via SOCKS5)"
sudo "${TUN2SOCKS}" -device ${TUN} -proxy "socks5://127.0.0.1:${SOCKS_PORT}" -interface "${DEFIF}" -loglevel warn >/tmp/tun2socks.log 2>&1 &
TUN_PID=$!
sleep 1
sudo ifconfig ${TUN} 198.18.0.1 198.18.0.2 up

echo ">> exempt private networks (keep on ${DEFIF})"
for net in "${EXEMPT_NETS[@]}"; do
    sudo route -n add -net "${net}" -interface "${DEFIF}" >/dev/null 2>&1 || \
        sudo route -n change -net "${net}" -interface "${DEFIF}" >/dev/null 2>&1 || \
        echo "   warn: could not exempt ${net}"
done

echo ">> route default through ${TUN}"
sudo route -n add -net 0.0.0.0/1 -interface ${TUN}
sudo route -n add -net 128.0.0.0/1 -interface ${TUN}

echo ">> ready"
echo ""
echo "   note: ICMP (ping) is NOT forwarded — SOCKS5 doesn't carry ICMP."
echo "         use 'mtr -T <host>' or 'curl' to test reachability."
echo ""
echo "   live view (TUI):    ${DIR}/tether-top -c"
echo "   menubar (SwiftBar): symlink ${DIR}/swiftbar/tether.1s.sh into the SwiftBar plugin dir"
echo ""
echo "   REST endpoints (JSON):"
echo "     curl -s http://localhost:${STATS_PORT}/live    | jq"
echo "     curl -s http://localhost:${STATS_PORT}/summary | jq"
echo "     curl -s http://localhost:${STATS_PORT}/stats   | jq"
echo ""
echo "   logs: /tmp/tether-shim.log  /tmp/tun2socks.log"
echo "   phone disconnect → auto-restart on re-attach."
echo "   ctrl-c to stop."

# --- supervisor loop: restart mac-shim when carrier dies (phone unplug/replug) ---
# Each loop iteration checks SHUTTING_DOWN to bail if a signal arrived.
while [ "$SHUTTING_DOWN" -eq 0 ]; do
    if ! kill -0 "${SHIM_PID}" 2>/dev/null; then
        echo ""
        echo ">> mac-shim exited; waiting for phone to re-attach (ctrl-c to quit)..."
        adb forward --remove tcp:${FRAME_PORT} 2>/dev/null || true
        adb forward --remove tcp:${STATS_PORT} 2>/dev/null || true
        # adb wait-for-device blocks; signal will interrupt it via on_signal trap.
        adb wait-for-device
        [ "$SHUTTING_DOWN" -eq 1 ] && break
        ensure_phone_running
        setup_forwards
        echo ">> restart mac-shim"
        "${DIR}/tether-shim" -listen 127.0.0.1:${SOCKS_PORT} -phone 127.0.0.1:${FRAME_PORT} >>/tmp/tether-shim.log 2>&1 &
        SHIM_PID=$!
        echo ">> back online"
    fi
    sleep 2
done
