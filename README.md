# tether-diag

USB tether replacement for Mac↔Android with per-flow stats. Bypasses kernel-level USB tethering (which is slow on this setup) and forwards Mac traffic through phone via SOCKS5-over-USB.

## Architecture

```
Mac apps → utun (hev-socks5-tunnel) → SOCKS5 → mac-shim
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
GOOS=linux GOARCH=arm64 go build -o ../mac/tether-server ./cmd/tether-server
```

Both binaries are statically linked. No runtime deps on phone.

## Run

```bash
brew install hev-socks5-tunnel    # one-time
./mac/tether.sh                   # asks for sudo (utun + route)
```

Stats:

```bash
curl -s http://localhost:9999/summary | jq
curl -s http://localhost:9999/stats | jq '.[-10:]'
```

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

Single bidirectional TCP carrier per Mac client. Stream IDs assigned monotonically by mac-shim. Both sides serialize writes.

## Layout

```
go/
  frame/                  # wire format, codec, tests
  carrier/                # mac-side: write-mutex + read-demux to per-stream channels
  cmd/mac-shim/           # SOCKS5 server, opens streams over carrier
  cmd/tether-server/      # frame server, opens native sockets, records stats
mac/
  hev-config.yaml         # tun2socks config
  tether.sh               # wrapper: push server, forward ports, start tunnel, trap cleanup
docs/superpowers/
  specs/                  # design doc
  plans/                  # original 17-task plan (mostly superseded by Go pivot)
```
