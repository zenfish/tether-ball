# USB Tether Diagnostic — Design

## Problem

Mac tethered to Android phone via USB (RNDIS/NCM). Phone's own bandwidth/latency is fine; routed traffic via tether is extremely slow. Cause unknown. Want a replacement tether path that (a) bypasses the slow kernel stack, (b) exposes per-flow stats so the bottleneck becomes visible.

## Approach

Skip kernel-level tether. Three components:

1. **Mac-side**: `hev-socks5-tunnel` (off-the-shelf userspace tun2socks) creates a utun, takes the default route, talks SOCKS5 to a local **mac-shim**.
2. **mac-shim** (Go binary): SOCKS5 server frontend on `127.0.0.1:1080`. Translates SOCKS5 (TCP CONNECT, UDP ASSOCIATE) into a custom **frame protocol** carried over a single `adb forward`-ed TCP connection.
3. **Phone-side** (Kotlin Android app): frame protocol server on `0.0.0.0:7777`. Demultiplexes streams, opens native phone sockets per stream. This is where stats are collected.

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

### Mac side

- `hev-socks5-tunnel` (Homebrew). Off-the-shelf.
- 10-line YAML config pointing at `127.0.0.1:1080`.
- **mac-shim** (Go binary, ~250 LOC):
  - Uses `github.com/things-go/go-socks5` library for SOCKS5 frontend.
  - Custom `Resolver`/`Dial` implementations: every CONNECT/UDP_ASSOCIATE allocates a new stream_id and sends `open-tcp`/`open-udp` frame to phone over single persistent TCP carrier conn.
  - Maintains stream_id → local conn map for demuxing inbound frames back to SOCKS5 client.
- Helper script: sets up `adb forward tcp:7777 tcp:7777`, starts mac-shim + hev-socks5-tunnel, restores default route on exit.
- Stats viewer: `curl localhost:9999/stats | jq` — phone's stats endpoint exposed via second `adb forward tcp:9999 tcp:9999`.

### Phone side (Android app, Kotlin)

Single-activity app. No VpnService — this is a normal app forwarding traffic that arrives on its server socket.

- **Frame server** on `0.0.0.0:7777` (only reachable via USB):
  - Single carrier conn per Mac client. Multiplexes many streams.
  - On `open-tcp(host,port)`: opens native `Socket(host, port)`, sends `open-ack` or `open-err`, then bridges `tcp-data` ↔ socket bytes.
  - On `open-udp(host,port)`: opens native `DatagramSocket`, sends `open-ack`, then bridges `udp-data` ↔ datagrams. Idle timeout 60s.
- **Stats collector**: per-stream record on open/close.
  - 5-tuple (dst host:port, proto), start/end time, bytes up/down
  - TCP: native socket connect latency (open-tcp received → connected)
  - First-byte time (open-ack sent → first downstream byte arrives)
  - Errors: connect failures, timeouts, resets — categorized
- **HTTP stats endpoint** on `127.0.0.1:9999`:
  - `GET /stats` → JSON dump of recent flows (ring buffer, last N=1000)
  - `GET /summary` → aggregates: p50/p95/p99 connect latency per dest, throughput, error counts
- **UI**: start/stop toggle, current stream count, total bytes.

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
