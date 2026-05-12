# Diagnostic Results — TEMPLATE

Fill in with comparison runs. Copy to `2026-MM-DD-final-results.md` and commit.

## Setup

- Phone: <model, OS version, carrier, signal strength at test location>
- Mac: <model, macOS version>
- Tether direction tested: <USB>
- Test location / time: <when, where>

## Baselines

Run each test three times, record median.

### A. Phone-native (no Mac involved)

Run on phone via Termux or `adb shell`:
- DNS lookup: `time dig +short @1.1.1.1 example.com`
- Speed test: `curl -o /dev/null -w "%{speed_download}\n" -s https://speed.cloudflare.com/__down?bytes=104857600`
- HTTPS RTT: `curl -o /dev/null -w "%{time_connect} %{time_starttransfer}\n" -s https://1.1.1.1`

| metric          | run 1 | run 2 | run 3 | median |
|-----------------|-------|-------|-------|--------|
| DNS (ms)        |       |       |       |        |
| download (MB/s) |       |       |       |        |
| TLS connect (s) |       |       |       |        |
| TTFB (s)        |       |       |       |        |

### B. Kernel USB tether (enable USB tethering in Android settings)

| metric          | run 1 | run 2 | run 3 | median |
|-----------------|-------|-------|-------|--------|
| DNS (ms)        |       |       |       |        |
| download (MB/s) |       |       |       |        |
| TLS connect (s) |       |       |       |        |
| TTFB (s)        |       |       |       |        |

### C. tether-diag SOCKS5 path (`./mac/tether.sh` running)

| metric          | run 1 | run 2 | run 3 | median |
|-----------------|-------|-------|-------|--------|
| DNS (ms)        |       |       |       |        |
| download (MB/s) |       |       |       |        |
| TLS connect (s) |       |       |       |        |
| TTFB (s)        |       |       |       |        |

## Per-flow analysis (from `/summary` after run C)

Top destinations by connect_p95:

| dst | count | bytes_up | bytes_down | connect_p50 | connect_p95 | connect_p99 | first_byte_p95 | errors |
|-----|------:|---------:|-----------:|------------:|------------:|------------:|---------------:|--------|

## L3/L4 fingerprint verification

Capture SYN from external observer (server you control), run through `p0f` or `nmap -O`:

```
nmap -O -Pn <observer_ip_from_phone_pov>
# or on observer: tcpdump -i any -nn 'tcp[tcpflags] & tcp-syn != 0' -c 5
```

Expected: Linux/Android kernel signature (TTL=64, MSS=1460 or carrier MTU, SACK enabled, timestamps on). NOT macOS.

Actual: <paste fingerprint>

## Conclusion

<one paragraph: what's the root cause of the kernel tether slowness as far
as these numbers tell us? Is it MTU? Bufferbloat? Specific protocol? DNS
resolver? Driver-level latency?>

## Action

<what to do about it — change phone APN settings? Use tether-diag long-term?
File a bug? Use a different phone?>
