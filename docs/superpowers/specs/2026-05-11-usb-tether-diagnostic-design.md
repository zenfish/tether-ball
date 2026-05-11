# USB Tether Diagnostic — Design

## Problem

Mac tethered to Android phone via USB (RNDIS/NCM). Phone's own bandwidth/latency is fine; routed traffic via tether is extremely slow. Cause unknown. Want a replacement tether path that (a) bypasses the slow kernel stack, (b) exposes per-flow stats so the bottleneck becomes visible.

## Approach

Skip kernel-level tether. Run a SOCKS5 server (TCP + UDP ASSOCIATE) on the phone. Tunnel Mac traffic to it over USB via `adb forward`. On the Mac, a userspace tun2socks shim (`hev-socks5-tunnel`) creates a utun, takes the default route, and forwards all packets through the SOCKS5 channel.

```
[Mac apps]
   │  default route
   ▼
[Mac utun (hev-socks5-tunnel)]
   │  SOCKS5 over TCP, UDP ASSOCIATE
   ▼
[localhost:1080 — adb forward]
   │  USB
   ▼
[Phone Android app: SOCKS5 server + stats]
   │  normal outbound sockets
   ▼
[Cellular / WiFi → internet]
```

Diagnostic value comes from instrumenting the SOCKS5 server: every flow is observed at the boundary where Mac traffic enters the phone, with full visibility into upstream socket behavior.

## Components

### Mac side

- `hev-socks5-tunnel` (Homebrew). Off-the-shelf.
- 10-line YAML config pointing at `127.0.0.1:1080`.
- Helper script: sets up `adb forward tcp:1080 tcp:1080`, starts tun2socks, restores default route on exit.
- Stats viewer: `curl localhost:9999/stats | jq` — phone's stats endpoint exposed via second `adb forward`.

### Phone side (Android app, Kotlin)

Single-activity app. No VpnService — this is a normal app forwarding traffic that arrives on its server socket.

- **SOCKS5 server** on `0.0.0.0:1080` (only reachable via USB anyway):
  - TCP CONNECT
  - UDP ASSOCIATE (carries DNS, QUIC, etc.)
  - No auth (USB-local)
- **Stats collector**: per-flow record on connect/close.
  - 5-tuple, start/end time, bytes up/down, peak throughput
  - TCP: handshake RTT (SYN→SYNACK measured locally), connection setup time
  - DNS: query → response latency (when UDP datagram dest port = 53)
  - Errors: connect failures, timeouts, resets — categorized
- **HTTP stats endpoint** on `127.0.0.1:9999`:
  - `GET /stats` → JSON dump of recent flows (ring buffer, last N=1000)
  - `GET /summary` → aggregates: avg/p50/p95/p99 RTT per dest, throughput histograms, error counts
- **UI**: start/stop toggle, current connection count, total bytes, link to stats.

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

1. Android app skeleton (Kotlin, single Activity, foreground Service for the SOCKS5 server).
2. SOCKS5 TCP CONNECT — minimal handshake, splice bytes, record stats on close.
3. SOCKS5 UDP ASSOCIATE — UDP relay socket, per-association NAT table, idle timeout.
4. Stats ring buffer + HTTP endpoint.
5. Mac wrapper script.
6. Validation: re-run pre-flight benchmarks against custom server, confirm parity. Inspect `/summary` for the diagnostic findings.

## Out of scope

- IPv6 (start with v4-only; add later if needed)
- Encryption (USB-local trust boundary)
- Multi-device support
- Persistent stats DB / historical comparison
- Mac GUI (CLI sufficient for diagnostic)
- VpnService-based capture of phone's own traffic
- Reusable polish; this is a diagnostic. Refactor later if it earns its keep.

## Risk / unknowns

- `hev-socks5-tunnel` UDP behavior on macOS — confirmed in their docs but worth verifying in pre-flight.
- macOS default-route mgmt: utun + `route` commands need care; helper script must restore on exit even on crash. Use `trap`.
- SOCKS5 UDP ASSOCIATE NAT timeout tuning — too short breaks DNS retry, too long leaks fds.
- adb USB throughput ceiling — historically ~30MB/s, plenty for diagnostic but not theoretical max of USB.
