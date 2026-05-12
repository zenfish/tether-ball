#!/usr/bin/env bash
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
TUN=utun9
FRAME_PORT=7777
STATS_PORT=9999
SOCKS_PORT=1080
TUN2SOCKS="${TUN2SOCKS:-$HOME/go/bin/tun2socks}"

# Networks routed via the existing default interface (NOT through phone):
# loopback, RFC1918 private, link-local, multicast, broadcast, CGNAT.
EXEMPT_NETS=(
    127.0.0.0/8
    10.0.0.0/8
    172.16.0.0/12
    192.168.0.0/16
    169.254.0.0/16
    100.64.0.0/10
    224.0.0.0/4
)

cleanup() {
    echo ">> teardown"
    sudo pkill -f "tun2socks .*${TUN}" 2>/dev/null || true
    pkill -f tether-shim 2>/dev/null || true
    adb shell pkill tether-server 2>/dev/null || true
    adb forward --remove tcp:${FRAME_PORT} 2>/dev/null || true
    adb forward --remove tcp:${STATS_PORT} 2>/dev/null || true
    sudo route -n delete -net 0.0.0.0/1 -interface ${TUN} 2>/dev/null || true
    sudo route -n delete -net 128.0.0.0/1 -interface ${TUN} 2>/dev/null || true
    for net in "${EXEMPT_NETS[@]}"; do
        sudo route -n delete -net "${net}" 2>/dev/null || true
    done
}
trap cleanup EXIT INT TERM

[ -x "${TUN2SOCKS}" ] || { echo "tun2socks not found at ${TUN2SOCKS}"; echo "install with: GOPROXY=https://proxy.golang.org,direct go install github.com/xjasonlyu/tun2socks/v2@latest"; exit 1; }

echo ">> push tether-server to phone"
adb push "${DIR}/tether-server" /data/local/tmp/tether-server
adb shell chmod 755 /data/local/tmp/tether-server

echo ">> start tether-server on phone"
adb shell pkill tether-server 2>/dev/null || true
adb shell "nohup /data/local/tmp/tether-server >/data/local/tmp/tether.log 2>&1 &"
sleep 1

echo ">> adb forward"
adb forward tcp:${FRAME_PORT} tcp:${FRAME_PORT}
adb forward tcp:${STATS_PORT} tcp:${STATS_PORT}

echo ">> start mac-shim (SOCKS5 -> frame proto)"
"${DIR}/tether-shim" -listen 127.0.0.1:${SOCKS_PORT} -phone 127.0.0.1:${FRAME_PORT} >/tmp/tether-shim.log 2>&1 &
sleep 0.5

# Pick a default-route interface to use as tun2socks's "interface" hint
# (so its outbound socket to 127.0.0.1:1080 doesn't loop back through itself)
DEFIF="$(route -n get default | awk '/interface:/ {print $2}')"
echo ">> default iface: ${DEFIF}"

echo ">> start tun2socks (creates ${TUN}, forwards via SOCKS5)"
sudo "${TUN2SOCKS}" -device ${TUN} -proxy "socks5://127.0.0.1:${SOCKS_PORT}" -interface "${DEFIF}" -loglevel warn >/tmp/tun2socks.log 2>&1 &
sleep 1

# tun2socks needs an IP on the tun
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
echo "   menubar (SwiftBar): ${DIR}/tether-top -s   (or install plugin: ln -s ${DIR}/swiftbar/tether.1s.sh \"\$HOME/Library/Application Support/SwiftBar/Plugins/\")"
echo ""
echo "   REST endpoints (JSON):"
echo "     curl -s http://localhost:${STATS_PORT}/live    | jq"
echo "     curl -s http://localhost:${STATS_PORT}/summary | jq"
echo "     curl -s http://localhost:${STATS_PORT}/stats   | jq"
echo ""
echo "   logs: /tmp/tether-shim.log  /tmp/tun2socks.log"
echo "   ctrl-c to stop"
wait
