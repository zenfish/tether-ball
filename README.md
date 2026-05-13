# tether-diag

USB tether replacement for Mac↔Android with per-flow stats. Bypasses kernel-level USB tethering (which is slow on this setup) and forwards Mac traffic through phone via SOCKS5 over `adb forward`.

## Architecture

```
Mac apps → utun (tun2socks) → SOCKS5 → mac-shim
                                          │ frame protocol
                                          ▼ adb forward (USB)
                                  tether-server (on phone)
                                          │ native sockets
                                          ▼
                                      internet
```

Phone-side runs as a regular non-root binary via `adb shell`. No root, no Termux, no Android app required. L3/L4 fingerprint matches phone (TTL, TCP options, IP ID) because outbound sockets are opened by phone's kernel.

## Build

```bash
cd go
go test ./...
go build -o ../mac/tether-shim ./cmd/mac-shim
go build -o ../mac/tether-top  ./cmd/tether-top
GOOS=linux GOARCH=arm64 go build -o ../mac/tether-server ./cmd/tether-server
```

Both phone-side binaries are statically linked. No runtime deps on phone. Bring your own JDK is not required.

## Run

One-time:

```bash
GOPROXY=https://proxy.golang.org,direct go install github.com/xjasonlyu/tun2socks/v2@latest
```

Then:

```bash
./mac/tether.sh                   # asks for sudo (utun + route)
```

Stops on `Ctrl-C`; trap restores routes.

Auto-restart on phone unplug/replug: the script supervises mac-shim and re-establishes the SOCKS5 path when the phone comes back. The tun + routes stay up across reconnects.

ICMP (ping) is NOT forwarded — SOCKS5 doesn't carry ICMP. Use `mtr -T <host>` or `curl` to test reachability.

## Live views

**Terminal:**

```bash
./mac/tether-top -c             # full-screen TUI, refreshes 1Hz
```

**macOS menubar (SwiftBar):**

```bash
brew install --cask swiftbar
ln -s "$(pwd)/mac/swiftbar/tether.1s.sh" "$HOME/Library/Application Support/SwiftBar/Plugins/"
```

SwiftBar auto-picks up the plugin and refreshes every second. Two-line label shows ▲ up (red) and ▼ down (blue), each with a 10-cell log10-decade VU bar. Click for full dropdown: TOTAL, per-proto, per-port, 60s sparkline, top flows by bytes, recent errors.

**Raw JSON:**

```bash
curl -s http://localhost:9999/live    | jq
curl -s http://localhost:9999/summary | jq
curl -s http://localhost:9999/stats   | jq '.[-10:]'
```

## Glossary

**Flow.** A single connection's lifetime. For TCP: one socket open → close. For UDP: a sequence of datagrams between the same `(host, port)` destination, expired by an idle timeout (60s default). One flow = one row in `/stats` = one native socket the phone opened on your behalf. Stats per flow: bytes up/down, connect latency, first-byte latency, error if any.

**Stream.** Same idea on the wire. One flow on the phone = one stream in the frame protocol = one `stream_id`. Mac-shim allocates stream IDs as Mac apps open connections; phone opens a corresponding native socket and shovels bytes both ways through the carrier conn.

**Carrier.** The single TCP connection between mac-shim and tether-server (over `adb forward tcp:7777`). All streams are multiplexed onto it. When the phone unplugs, the carrier breaks; mac-shim exits non-zero and `tether.sh`'s supervisor restarts it on re-attach.

## Frame protocol

```
[type:1][stream_id:4 BE][len:2 BE][payload:len]

types:
  0x01 open-tcp   payload = "host\0port"
  0x02 tcp-data   payload = bytes
  0x03 tcp-close  payload = empty
  0x04 open-udp   payload = "host\0port"
  0x05 udp-data   payload = bytes (one datagram)
  0x06 udp-close  payload = empty
  0x07 open-ack   payload = empty
  0x08 open-err   payload = error string
```

Single bidirectional TCP carrier per Mac client. Stream IDs assigned monotonically by mac-shim. Both sides serialize writes through a single mutex. Carrier-side connection drop (phone unplug) signaled via `carrier.Done()`; mac-shim exits non-zero on disconnect for the supervisor to restart.

## Persistence

Phone-side state (flow ring buffer + error history) is saved to `/data/local/tmp/tether.state.json` every 30s and on SIGTERM. Restored on startup. Live cumulative byte counters are NOT persisted (would distort instantaneous bps).

## Layout

```
go/
  frame/                  # wire format, codec, tests
  carrier/                # mac-side TCP mux/demux + Done() on disconnect
  cmd/mac-shim/           # SOCKS5 server frontend, frame-protocol client
  cmd/tether-server/      # frame-protocol server, native sockets, stats
  cmd/tether-top/         # live view: TUI (-c) and SwiftBar (-s)
mac/
  tether.sh               # supervisor: push server, forward ports, run tun, restart on replug
  tether-shim             # built: mac-shim binary
  tether-server           # built: linux/arm64 phone binary
  tether-top              # built: live view binary
  swiftbar/tether.1s.sh   # SwiftBar plugin (1s refresh)
docs/superpowers/
  specs/                  # design doc (with pivot banner)
  plans/                  # original task plan (mostly superseded)
README.md
```
