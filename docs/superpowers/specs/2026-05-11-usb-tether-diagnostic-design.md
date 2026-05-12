# USB Tether Diagnostic — Design

> **Status (2026-05-12):** Built and validated. The implementation followed
> this spec EXCEPT the phone-side: AGP transitive deps wouldn't download over
> the slow tether we were trying to debug (which is exactly the bug). Pivoted
> to a Go binary deployed via `adb push` instead of a Kotlin Android app.
> The Mac-shim + frame protocol designs were unchanged. See commit `6cde3fb`
> for the pivot. Sections below tagged **[Kotlin]** describe the original
> plan; **[Go]** sections describe what shipped.

## Problem

Mac tethered to Android phone via USB (RNDIS/NCM). Phone's own bandwidth/latency is fine; routed traffic via tether is extremely slow. Cause unknown. Want a replacement tether path that (a) bypasses the slow kernel stack, (b) exposes per-flow stats so the bottleneck becomes visible.

## Approach

Skip kernel-level tether. Three components:

1. **Mac-side userspace tun2socks**: creates a utun, takes the default route, talks SOCKS5 to a local **mac-shim**.
   - **[Go, shipped]**: `xjasonlyu/tun2socks` (`go install github.com/xjasonlyu/tun2socks/v2@latest`).
   - [Kotlin, planned]: `hev-socks5-tunnel` (not in Homebrew; dropped).
2. **mac-shim** (Go binary): SOCKS5 server frontend on `127.0.0.1:1080`. Translates SOCKS5 (TCP CONNECT, UDP ASSOCIATE) into a custom **frame protocol** carried over a single `adb forward`-ed TCP connection. **[unchanged]**
3. **Phone-side frame server**: frame protocol server on `0.0.0.0:7777`. Demultiplexes streams, opens native phone sockets per stream. This is where stats are collected.
   - **[Go, shipped]**: single static binary cross-compiled `GOOS=linux GOARCH=arm64`, pushed to `/data/local/tmp/tether-server` via `adb push`, run via `adb shell`. No root, no Termux, no Android app, no UI.
   - [Kotlin, planned]: foreground-service Android app with Activity-based start/stop UI. Dropped because AGP transitive deps couldn't download.

```
[Mac apps]
   │  default route
   ▼
[Mac utun (hev-socks5-tunnel)]
   │  SOCKS5 (TCP CONNECT + UDP ASSOCIATE)
   ▼
[mac-shim (localhost:1080)]
   │  frame protocol over single TCP conn
   ▼
[adb forward tcp:7777 tcp:7777]
   │  USB (TCP only)
   ▼
[Phone Android app: frame server + stats]
   │  native outbound sockets per stream
   ▼
[Cellular / WiFi → internet]
```

**Why mac-shim instead of phone-side SOCKS5:** `adb forward` is TCP-only. Standard SOCKS5 UDP ASSOCIATE sends UDP datagrams direct to a relay port — won't traverse USB. Mac-shim multiplexes both TCP and UDP streams into a single TCP carrier; phone-side de-multiplexes back to native sockets.

**Network indistinguishability (L3/L4):** Phone opens native sockets per upstream connection. TTL, TCP window/MSS/options, IP ID generation, TCP timestamps, and p0f/Nmap OS fingerprint are all set by phone's kernel. Externally indistinguishable from native phone traffic at L3/L4. App-layer fingerprints (TLS ClientHello/JA3, HTTP/2 SETTINGS) are not modified — out of scope.

**Frame protocol** (our wire format, length-prefixed binary):

```
[type:1][stream_id:4 BE][len:2 BE][payload:len bytes]

types:
  0x01  open-tcp   payload = "host\0port"  (port as ASCII decimal)
  0x02  tcp-data   payload = bytes
  0x03  tcp-close  payload = empty
  0x04  open-udp   payload = "host\0port"
  0x05  udp-data   payload = bytes (one datagram)
  0x06  udp-close  payload = empty
  0x07  open-ack   payload = empty (server confirms open succeeded)
  0x08  open-err   payload = error string
```

Diagnostic value comes from instrumenting the phone-side frame server: every stream is observed at the boundary where Mac traffic enters the phone, with full visibility into upstream socket behavior.

## Components

### Mac side **[Go, shipped]**

- `xjasonlyu/tun2socks` (Go binary). Installed via `go install`.
- **mac-shim** (Go binary, `go/cmd/mac-shim`):
  - Implements SOCKS5 protocol directly (no external SOCKS5 library — go-socks5 didn't expose enough hooks for UDP).
  - Each CONNECT/UDP_ASSOCIATE allocates a new stream_id and sends `open-tcp`/`open-udp` over single persistent TCP carrier conn (`go/carrier`).
  - Maintains stream_id → local conn map for demuxing inbound frames back to SOCKS5 client.
  - **Exits non-zero when carrier conn breaks** (via `carrier.Done()`), so the supervisor in `tether.sh` can restart it on phone unplug/replug.
- `mac/tether.sh`: supervisor loop. Sets up `adb forward tcp:7777 tcp:7777` and `tcp:9999 tcp:9999`, pushes the phone-side server, starts tun2socks + mac-shim, exempts RFC1918/loopback from the tun route, restores everything on EXIT. While running, supervises mac-shim and restarts on phone re-attach.
- `mac/tether-top` (Go binary): live view (`-c` TUI, `-s` SwiftBar plugin output).
- `mac/swiftbar/tether.1s.sh`: SwiftBar plugin (1-sec refresh) — `exec`s `tether-top -s`.

### Phone side **[Go, shipped]**

Single static binary at `/data/local/tmp/tether-server`, pushed via `adb push` and started by `tether.sh` via `adb shell`. No Android app, no Termux, no root.

- **Frame server** on `0.0.0.0:7777` (only reachable via USB):
  - Single carrier conn per Mac client. Multiplexes many streams.
  - On `open-tcp(host,port)`: `net.Dial("tcp", "host:port")`, sends `open-ack` or `open-err`, then bridges `tcp-data` ↔ socket bytes.
  - On `open-udp(host,port)`: `net.ListenUDP`, sends `open-ack`, then bridges `udp-data` ↔ datagrams. Idle timeout 60s.
- **Stats collector**: per-stream record on open/close.
  - 5-tuple (dst host:port, proto), start/end time, bytes up/down
  - TCP: native socket connect latency
  - First-byte time
  - Errors: connect failures, timeouts, resets — categorized
- **Live counters** (`go/cmd/tether-server/live.go`):
  - Per-second rolling totals across last 60 seconds → sparkline.
  - Per-(proto, port) cumulative byte counters → /live `proto` block.
  - Errors ring (last 50).
  - Pseudo-protocols: `udp:53` → `dns`, `udp:443` → `quic`.
- **HTTP stats endpoint** on `127.0.0.1:9999`:
  - `GET /stats` → JSON dump of recent flows (ring buffer, last N=1000)
  - `GET /summary` → aggregates: p50/p95/p99 connect latency per dest, throughput, error counts
  - `GET /live` → current bps total + per-proto-port breakdown + 60s sparkline (up/down) + top flows by bytes + recent errors.
- **Persistence**: Flow ring + errors saved to `/data/local/tmp/tether.state.json` every 30s and on SIGTERM. Loaded on startup. Live cumul counters intentionally NOT persisted (would distort bps deltas on restart).
- **No UI**: phone-side is headless; users view stats via `tether-top` or `curl localhost:9999/...`.

### Stats schema

```json
{
  "flow_id": "...",
  "proto": "tcp|udp",
  "src": "10.0.0.1:54321",
  "dst": "1.2.3.4:443",
  "started_ms": 0,
  "duration_ms": 0,
  "bytes_up": 0,
  "bytes_down": 0,
  "tcp_handshake_ms": 0,
  "first_byte_ms": 0,
  "error": null
}
```

## Pre-flight (Phase 0)

Before writing any code, validate the architecture works and confirms the diagnosis:

1. Install `Every Proxy` (or `SocksDroid`) from Play Store on phone — existing SOCKS5+UDP server.
2. `brew install hev-socks5-tunnel` on Mac.
3. `adb forward tcp:1080 tcp:1080`
4. Start tun2socks pointing at `127.0.0.1:1080`.
5. Benchmark: `speedtest-cli`, `curl -w` timing, DNS lookup latency. Compare against (a) phone-native, (b) kernel tether.

Decision gate:
- **If SOCKS5 path is fast** → architecture validated, kernel tether confirmed as bottleneck, proceed to Phase 1 build for proper stats.
- **If SOCKS5 path is also slow** → bottleneck is upstream of phone's user-space network stack (radio, carrier, MTU at cellular interface). Pivot to raw-IP visibility variant (separate spec).

## Phase 1 — Build

Only after pre-flight passes:

1. Android app skeleton (Kotlin, single Activity, foreground Service).
2. Frame protocol parse/encode (shared logic, TDD).
3. Stats ring buffer + per-dest summary aggregates (TDD).
4. Phone-side TCP stream handler (open-tcp → native socket → bridge bytes, stats).
5. Phone-side UDP stream handler (open-udp → DatagramSocket → bridge datagrams, idle sweep, stats).
6. Phone-side frame server (accept carrier conn, demux streams).
7. HTTP stats endpoint (`/stats`, `/summary`).
8. Foreground service + UI.
9. mac-shim Go binary: SOCKS5 frontend → frame protocol client.
10. Mac wrapper script.
11. Validation: TCP works (curl), UDP works (dig), benchmarks match Phase 0, inspect `/summary` for diagnostic findings.

## Out of scope

- IPv6 (start with v4-only; add later if needed)
- Encryption (USB-local trust boundary)
- Multi-device support
- Persistent stats DB / historical comparison
- Mac GUI (CLI sufficient for diagnostic)
- VpnService-based capture of phone's own traffic
- Reusable polish; this is a diagnostic. Refactor later if it earns its keep.

## Risk / unknowns

- `hev-socks5-tunnel` UDP behavior on macOS — confirmed in their docs but worth verifying in pre-flight (TCP only; UDP path validated end-to-end in Phase 1).
- macOS default-route mgmt: utun + `route` commands need care; helper script must restore on exit even on crash. Use `trap`.
- UDP idle timeout tuning — too short breaks DNS retry, too long leaks fds. Default 60s.
- adb USB throughput ceiling — historically ~30MB/s, plenty for diagnostic but not theoretical max of USB.
- Frame protocol back-pressure — if one slow upstream stalls, others must not block. Per-stream bounded queue + drop-or-pause policy needed (start simple: per-stream goroutine/thread, OS socket buffers as queue).
- Stream-id collision/wraparound — use 32-bit space, monotonically incrementing, never reuse within session.
