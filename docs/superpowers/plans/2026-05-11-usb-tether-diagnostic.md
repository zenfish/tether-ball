# USB Tether Diagnostic Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build a custom Mac↔Android USB tether (SOCKS5 frontend on Mac, custom frame protocol over `adb forward`, native socket forwarding on phone) with per-flow stats to diagnose why kernel-level tethering is slow.

**Architecture:** Mac runs `hev-socks5-tunnel` → talks SOCKS5 to local **mac-shim** (Go) → mac-shim translates to a custom frame protocol carried over single TCP carrier conn via `adb forward` → phone-side **frame server** (Kotlin Android app) demultiplexes streams and opens native phone sockets. Stats collected on phone at the boundary where native sockets are opened.

**Tech Stack:** Kotlin (Android, JVM 17), Gradle (Kotlin DSL), NanoHTTPD, JUnit5 + kotlin.test (JVM unit tests), Go 1.22 (`github.com/things-go/go-socks5`), `hev-socks5-tunnel` (Mac), bash (Mac wrapper).

---

## Frame Protocol (Wire Format)

```
[type:1 byte][stream_id:4 bytes BE][len:2 bytes BE][payload:len bytes]

types:
  0x01  open-tcp   payload = "host\0port"   (port = ASCII decimal)
  0x02  tcp-data   payload = bytes
  0x03  tcp-close  payload = empty
  0x04  open-udp   payload = "host\0port"
  0x05  udp-data   payload = bytes (one datagram)
  0x06  udp-close  payload = empty
  0x07  open-ack   payload = empty
  0x08  open-err   payload = error string (utf-8)
```

Single bidirectional TCP carrier per Mac client. Stream IDs assigned by mac-shim, monotonically increasing 32-bit. Both sides must serialize writes to the carrier (one writer per side).

---

## File Structure

```
android/
  settings.gradle.kts
  build.gradle.kts
  app/
    build.gradle.kts
    src/main/
      AndroidManifest.xml
      java/me/droid/tether/
        MainActivity.kt              # UI: start/stop, counts
        TetherService.kt             # ForegroundService
        frame/
          FrameType.kt               # enum
          Frame.kt                   # data class
          FrameCodec.kt              # parse/encode (TDD)
          FrameWriter.kt             # synchronized writer
          FrameServer.kt             # accept loop + dispatch
        stream/
          TcpStream.kt               # one TCP stream lifecycle
          UdpStream.kt               # one UDP stream lifecycle
          StreamRegistry.kt          # stream_id → stream map
        stats/
          Flow.kt                    # data class
          FlowRecorder.kt            # ring buffer (TDD)
          Summary.kt                 # aggregates (TDD)
          StatsHttpServer.kt         # /stats /summary
      res/layout/activity_main.xml
      res/values/strings.xml
    src/test/java/me/droid/tether/
      frame/FrameCodecTest.kt
      stats/FlowRecorderTest.kt
      stats/SummaryTest.kt
mac/
  shim/
    go.mod
    main.go                          # CLI entry
    frame/
      frame.go                       # codec
      frame_test.go
    carrier/
      carrier.go                     # single TCP conn + write mutex + read demux
    socks/
      handler.go                     # go-socks5 Dial/Resolver impls
  hev-config.yaml
  tether.sh
README.md
```

---

## Phase 0 — Pre-flight Validation

### Task P0: Validate TCP path with off-the-shelf tools

**Files:** none (manual)

This validates: (a) `hev-socks5-tunnel` works on macOS, (b) the tun + default-route trick reaches our SOCKS5 endpoint, (c) bypassing kernel tether actually fixes the slowness. UDP is NOT validated here — adb is TCP-only and existing SOCKS5 servers won't work for UDP across `adb forward`. UDP gets validated end-to-end in Phase 1.

- [ ] **Step 1: Install Mac tun2socks**

```bash
brew install hev-socks5-tunnel
```

Expected: binary at `$(brew --prefix)/bin/hev-socks5-tunnel`.

- [ ] **Step 2: Install SOCKS5 server on phone (TCP only is fine)**

Manual: install **Every Proxy** from Play Store. Configure SOCKS5 on port 1080. Start it.

- [ ] **Step 3: Set up adb forward**

```bash
adb forward tcp:1080 tcp:1080
```

Expected: prints `1080`.

- [ ] **Step 4: Write hev-socks5-tunnel preflight config**

Create `/tmp/hev-preflight.yaml`:

```yaml
tunnel:
  name: utun8
  mtu: 1500
  ipv4: 198.18.0.1
socks5:
  address: 127.0.0.1
  port: 1080
  udp: udp
misc:
  log-level: warn
  log-file: /tmp/hev.log
```

- [ ] **Step 5: Start tun2socks**

```bash
sudo hev-socks5-tunnel /tmp/hev-preflight.yaml &
sleep 1
ifconfig utun8
```

Expected: utun8 exists with 198.18.0.1/32.

- [ ] **Step 6: Route a TCP test through tun**

```bash
sudo route -n add -host 1.1.1.1 -interface utun8
```

- [ ] **Step 7: Benchmark TCP via SOCKS5 path**

```bash
ping -c 20 1.1.1.1     # via tun → expect timeouts (ICMP not handled by SOCKS5)
curl -o /dev/null -w "tcp_handshake=%{time_connect}s ttfb=%{time_starttransfer}s speed=%{speed_download}B/s\n" \
     -s https://1.1.1.1
```

Record TTFB and speed.

- [ ] **Step 8: Compare against (a) kernel tether, (b) phone-native**

Disable SOCKS5 path (`sudo route delete -host 1.1.1.1`). Re-enable kernel USB tether. Repeat benchmark. Then SSH into phone (Termux + sshd, or run `curl` via `adb shell`) and benchmark on-device. Record both.

- [ ] **Step 9: Decision gate**

- SOCKS5 TCP path fast, kernel tether slow → **kernel stack confirmed as bottleneck. Proceed Phase 1.**
- SOCKS5 path also slow → **bottleneck upstream of phone's userspace. STOP. Pivot to raw-IP variant (separate spec).**

- [ ] **Step 10: Tear down**

```bash
sudo route delete -host 1.1.1.1
sudo pkill -f hev-socks5-tunnel
adb forward --remove tcp:1080
```

- [ ] **Step 11: Commit results**

Create `docs/superpowers/specs/2026-05-11-preflight-results.md` with raw numbers + decision. Commit:

```bash
git add docs/superpowers/specs/2026-05-11-preflight-results.md
git commit -m "preflight: validate TCP path via SOCKS5 over USB"
```

---

## Phase 1 — Build

### Task 1: Android project scaffold

**Files:**
- Create: `android/settings.gradle.kts`
- Create: `android/build.gradle.kts`
- Create: `android/app/build.gradle.kts`
- Create: `android/gradle.properties`
- Create: `android/app/src/main/AndroidManifest.xml`
- Create: `android/app/src/main/java/me/droid/tether/MainActivity.kt`
- Create: `android/app/src/main/res/layout/activity_main.xml`
- Create: `android/app/src/main/res/values/strings.xml`

- [ ] **Step 1: Write `android/settings.gradle.kts`**

```kotlin
pluginManagement {
    repositories { google(); mavenCentral(); gradlePluginPortal() }
}
dependencyResolutionManagement {
    repositoriesMode.set(RepositoriesMode.FAIL_ON_PROJECT_REPOS)
    repositories { google(); mavenCentral() }
}
rootProject.name = "tether"
include(":app")
```

- [ ] **Step 2: Write `android/build.gradle.kts`**

```kotlin
plugins {
    id("com.android.application") version "8.5.0" apply false
    id("org.jetbrains.kotlin.android") version "1.9.24" apply false
    id("org.jetbrains.kotlin.plugin.serialization") version "1.9.24" apply false
}
```

- [ ] **Step 3: Write `android/app/build.gradle.kts`**

```kotlin
plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
    id("org.jetbrains.kotlin.plugin.serialization")
}
android {
    namespace = "me.droid.tether"
    compileSdk = 34
    defaultConfig {
        applicationId = "me.droid.tether"
        minSdk = 26
        targetSdk = 34
        versionCode = 1
        versionName = "0.1"
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    kotlinOptions { jvmTarget = "17" }
    testOptions { unitTests.isReturnDefaultValues = true }
}
dependencies {
    implementation("androidx.core:core-ktx:1.13.1")
    implementation("androidx.appcompat:appcompat:1.7.0")
    implementation("org.nanohttpd:nanohttpd:2.3.1")
    implementation("org.jetbrains.kotlinx:kotlinx-serialization-json:1.6.3")
    testImplementation("org.junit.jupiter:junit-jupiter:5.10.2")
    testImplementation("org.jetbrains.kotlin:kotlin-test:1.9.24")
}
tasks.withType<Test> { useJUnitPlatform() }
```

- [ ] **Step 4: Write `android/gradle.properties`**

```properties
org.gradle.jvmargs=-Xmx2048m
android.useAndroidX=true
kotlin.code.style=official
```

- [ ] **Step 5: Write `android/app/src/main/AndroidManifest.xml`**

```xml
<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android">
    <uses-permission android:name="android.permission.INTERNET"/>
    <uses-permission android:name="android.permission.FOREGROUND_SERVICE"/>
    <uses-permission android:name="android.permission.FOREGROUND_SERVICE_DATA_SYNC"/>
    <uses-permission android:name="android.permission.POST_NOTIFICATIONS"/>
    <application
        android:label="@string/app_name"
        android:allowBackup="false">
        <activity android:name=".MainActivity" android:exported="true">
            <intent-filter>
                <action android:name="android.intent.action.MAIN"/>
                <category android:name="android.intent.category.LAUNCHER"/>
            </intent-filter>
        </activity>
    </application>
</manifest>
```

- [ ] **Step 6: Write `android/app/src/main/res/values/strings.xml`**

```xml
<?xml version="1.0" encoding="utf-8"?>
<resources>
    <string name="app_name">Tether Diag</string>
</resources>
```

- [ ] **Step 7: Write minimal `MainActivity.kt`**

```kotlin
package me.droid.tether

import android.app.Activity
import android.os.Bundle

class MainActivity : Activity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_main)
    }
}
```

- [ ] **Step 8: Write `activity_main.xml`**

```xml
<?xml version="1.0" encoding="utf-8"?>
<LinearLayout xmlns:android="http://schemas.android.com/apk/res/android"
    android:orientation="vertical"
    android:padding="16dp"
    android:layout_width="match_parent"
    android:layout_height="match_parent">
    <TextView android:id="@+id/status"
        android:text="stopped"
        android:layout_width="match_parent"
        android:layout_height="wrap_content"/>
</LinearLayout>
```

- [ ] **Step 9: Build it**

```bash
cd android && ./gradlew assembleDebug
```

Expected: BUILD SUCCESSFUL, APK at `app/build/outputs/apk/debug/app-debug.apk`. (If wrapper missing: `gradle wrapper` first.)

- [ ] **Step 10: Commit**

```bash
git add android/
git commit -m "scaffold: android app skeleton"
```

---

### Task 2: Frame codec (TDD)

**Files:**
- Create: `android/app/src/main/java/me/droid/tether/frame/FrameType.kt`
- Create: `android/app/src/main/java/me/droid/tether/frame/Frame.kt`
- Create: `android/app/src/test/java/me/droid/tether/frame/FrameCodecTest.kt`
- Create: `android/app/src/main/java/me/droid/tether/frame/FrameCodec.kt`

- [ ] **Step 1: Write `FrameType.kt`**

```kotlin
package me.droid.tether.frame

enum class FrameType(val code: Byte) {
    OPEN_TCP(0x01),
    TCP_DATA(0x02),
    TCP_CLOSE(0x03),
    OPEN_UDP(0x04),
    UDP_DATA(0x05),
    UDP_CLOSE(0x06),
    OPEN_ACK(0x07),
    OPEN_ERR(0x08);

    companion object {
        fun from(b: Byte): FrameType =
            values().firstOrNull { it.code == b }
                ?: throw IllegalArgumentException("unknown frame type 0x${"%02x".format(b)}")
    }
}
```

- [ ] **Step 2: Write `Frame.kt`**

```kotlin
package me.droid.tether.frame

data class Frame(val type: FrameType, val streamId: Int, val payload: ByteArray) {
    override fun equals(other: Any?): Boolean {
        if (this === other) return true
        if (other !is Frame) return false
        return type == other.type && streamId == other.streamId && payload.contentEquals(other.payload)
    }
    override fun hashCode(): Int =
        31 * (31 * type.hashCode() + streamId) + payload.contentHashCode()
}

fun parseHostPort(payload: ByteArray): Pair<String, Int> {
    val nul = payload.indexOf(0.toByte())
    require(nul > 0 && nul < payload.size - 1) { "bad host\\0port payload" }
    val host = String(payload, 0, nul, Charsets.UTF_8)
    val port = String(payload, nul + 1, payload.size - nul - 1, Charsets.UTF_8).toInt()
    return host to port
}

fun encodeHostPort(host: String, port: Int): ByteArray {
    val h = host.toByteArray(Charsets.UTF_8)
    val p = port.toString().toByteArray(Charsets.UTF_8)
    return h + byteArrayOf(0) + p
}
```

- [ ] **Step 3: Write failing test**

```kotlin
package me.droid.tether.frame

import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import kotlin.test.Test
import kotlin.test.assertContentEquals
import kotlin.test.assertEquals
import kotlin.test.assertNull

class FrameCodecTest {
    @Test fun roundTripOpenTcp() {
        val payload = encodeHostPort("example.com", 443)
        val f = Frame(FrameType.OPEN_TCP, 42, payload)
        val out = ByteArrayOutputStream()
        FrameCodec.write(out, f)
        val parsed = FrameCodec.read(ByteArrayInputStream(out.toByteArray()))!!
        assertEquals(FrameType.OPEN_TCP, parsed.type)
        assertEquals(42, parsed.streamId)
        assertContentEquals(payload, parsed.payload)
    }
    @Test fun parsesTwoFramesBackToBack() {
        val out = ByteArrayOutputStream()
        FrameCodec.write(out, Frame(FrameType.TCP_DATA, 1, byteArrayOf(0xAA.toByte())))
        FrameCodec.write(out, Frame(FrameType.TCP_CLOSE, 1, ByteArray(0)))
        val ins = ByteArrayInputStream(out.toByteArray())
        val a = FrameCodec.read(ins)!!
        val b = FrameCodec.read(ins)!!
        assertEquals(FrameType.TCP_DATA, a.type)
        assertEquals(FrameType.TCP_CLOSE, b.type)
    }
    @Test fun returnsNullOnEof() {
        assertNull(FrameCodec.read(ByteArrayInputStream(ByteArray(0))))
    }
    @Test fun zeroLenPayload() {
        val out = ByteArrayOutputStream()
        FrameCodec.write(out, Frame(FrameType.TCP_CLOSE, 7, ByteArray(0)))
        val parsed = FrameCodec.read(ByteArrayInputStream(out.toByteArray()))!!
        assertEquals(0, parsed.payload.size)
    }
    @Test fun hostPortRoundTrip() {
        val (h, p) = parseHostPort(encodeHostPort("1.2.3.4", 80))
        assertEquals("1.2.3.4", h)
        assertEquals(80, p)
    }
}
```

- [ ] **Step 4: Run, expect fail**

```bash
cd android && ./gradlew :app:test --tests "*FrameCodecTest*"
```

Expected: compile error (FrameCodec missing).

- [ ] **Step 5: Implement `FrameCodec.kt`**

```kotlin
package me.droid.tether.frame

import java.io.DataInputStream
import java.io.DataOutputStream
import java.io.InputStream
import java.io.OutputStream

object FrameCodec {
    fun write(out: OutputStream, f: Frame) {
        require(f.payload.size <= 0xFFFF) { "payload too large" }
        val d = DataOutputStream(out)
        d.writeByte(f.type.code.toInt())
        d.writeInt(f.streamId)
        d.writeShort(f.payload.size)
        d.write(f.payload)
        d.flush()
    }
    /** Returns null on clean EOF before header. Throws on partial read. */
    fun read(ins: InputStream): Frame? {
        val d = DataInputStream(ins)
        val typeByte = try { d.readByte() } catch (_: java.io.EOFException) { return null }
        val streamId = d.readInt()
        val len = d.readUnsignedShort()
        val payload = ByteArray(len)
        d.readFully(payload)
        return Frame(FrameType.from(typeByte), streamId, payload)
    }
}
```

- [ ] **Step 6: Run, expect pass**

```bash
./gradlew :app:test --tests "*FrameCodecTest*"
```

Expected: 5 tests pass.

- [ ] **Step 7: Commit**

```bash
git add android/app/src/main/java/me/droid/tether/frame/ \
        android/app/src/test/java/me/droid/tether/frame/
git commit -m "frame: codec with host\\0port helpers"
```

---

### Task 3: Flow + FlowRecorder (TDD)

**Files:**
- Create: `android/app/src/main/java/me/droid/tether/stats/Flow.kt`
- Create: `android/app/src/test/java/me/droid/tether/stats/FlowRecorderTest.kt`
- Create: `android/app/src/main/java/me/droid/tether/stats/FlowRecorder.kt`

- [ ] **Step 1: Write `Flow.kt`**

```kotlin
package me.droid.tether.stats

import kotlinx.serialization.Serializable

@Serializable
data class Flow(
    val flowId: Int,                  // = stream_id
    val proto: String,                // "tcp" | "udp"
    val dst: String,                  // "host:port"
    val startedMs: Long,
    var durationMs: Long = 0,
    var bytesUp: Long = 0,
    var bytesDown: Long = 0,
    var connectMs: Long = -1,         // native socket connect latency
    var firstByteMs: Long = -1,
    var error: String? = null
)
```

- [ ] **Step 2: Write failing test**

```kotlin
package me.droid.tether.stats

import kotlin.test.Test
import kotlin.test.assertEquals

class FlowRecorderTest {
    @Test fun appendUnderCapacity() {
        val r = FlowRecorder(capacity = 3)
        r.add(Flow(1, "tcp", "1.1.1.1:80", 1))
        r.add(Flow(2, "tcp", "1.1.1.1:80", 2))
        assertEquals(listOf(1, 2), r.snapshot().map { it.flowId })
    }
    @Test fun evictsOldestPastCapacity() {
        val r = FlowRecorder(capacity = 2)
        r.add(Flow(1, "tcp", "x", 1))
        r.add(Flow(2, "tcp", "x", 2))
        r.add(Flow(3, "tcp", "x", 3))
        assertEquals(listOf(2, 3), r.snapshot().map { it.flowId })
    }
    @Test fun snapshotIsIndependent() {
        val r = FlowRecorder(capacity = 5)
        r.add(Flow(1, "tcp", "x", 1))
        val snap = r.snapshot()
        r.add(Flow(2, "tcp", "x", 2))
        assertEquals(1, snap.size)
    }
}
```

- [ ] **Step 3: Run, expect fail**

```bash
./gradlew :app:test --tests "*FlowRecorderTest*"
```

- [ ] **Step 4: Implement `FlowRecorder.kt`**

```kotlin
package me.droid.tether.stats

class FlowRecorder(private val capacity: Int = 1000) {
    private val lock = Any()
    private val buf = ArrayDeque<Flow>(capacity)

    fun add(f: Flow) = synchronized(lock) {
        if (buf.size >= capacity) buf.removeFirst()
        buf.addLast(f)
    }

    fun snapshot(): List<Flow> = synchronized(lock) { buf.toList() }
}
```

- [ ] **Step 5: Run, expect pass**

```bash
./gradlew :app:test --tests "*FlowRecorderTest*"
```

- [ ] **Step 6: Commit**

```bash
git add android/app/src/main/java/me/droid/tether/stats/Flow.kt \
        android/app/src/main/java/me/droid/tether/stats/FlowRecorder.kt \
        android/app/src/test/java/me/droid/tether/stats/FlowRecorderTest.kt
git commit -m "stats: flow type + ring buffer recorder"
```

---

### Task 4: Summary aggregates (TDD)

**Files:**
- Create: `android/app/src/test/java/me/droid/tether/stats/SummaryTest.kt`
- Create: `android/app/src/main/java/me/droid/tether/stats/Summary.kt`

- [ ] **Step 1: Write failing test**

```kotlin
package me.droid.tether.stats

import kotlin.test.Test
import kotlin.test.assertEquals

class SummaryTest {
    private fun mk(dst: String, conn: Long, err: String? = null) =
        Flow(0, "tcp", dst, 0, connectMs = conn, error = err)

    @Test fun aggregatesByDest() {
        val flows = listOf(mk("1.1.1.1:80", 10), mk("1.1.1.1:80", 30), mk("8.8.8.8:53", 5))
        val s = Summary.from(flows)
        val one = s.perDest.first { it.dst == "1.1.1.1:80" }
        assertEquals(2, one.count)
        assertEquals(30, one.connectP95)
    }
    @Test fun countsErrors() {
        val flows = listOf(mk("x:1", 0, "ETIMEDOUT"), mk("x:1", 0, "ETIMEDOUT"), mk("x:1", 0))
        val s = Summary.from(flows)
        assertEquals(mapOf("ETIMEDOUT" to 2), s.perDest.first().errors)
    }
}
```

- [ ] **Step 2: Run, expect fail**

```bash
./gradlew :app:test --tests "*SummaryTest*"
```

- [ ] **Step 3: Implement `Summary.kt`**

```kotlin
package me.droid.tether.stats

import kotlinx.serialization.Serializable

@Serializable
data class DestSummary(
    val dst: String,
    val count: Int,
    val bytesUp: Long,
    val bytesDown: Long,
    val connectP50: Long,
    val connectP95: Long,
    val connectP99: Long,
    val firstByteP50: Long,
    val firstByteP95: Long,
    val errors: Map<String, Int>
)

@Serializable
data class Summary(val perDest: List<DestSummary>) {
    companion object {
        fun from(flows: List<Flow>): Summary {
            val grouped = flows.groupBy { it.dst }
            val per = grouped.map { (dst, fs) ->
                val conn = fs.map { it.connectMs }.filter { it >= 0 }.sorted()
                val fb = fs.map { it.firstByteMs }.filter { it >= 0 }.sorted()
                DestSummary(
                    dst = dst,
                    count = fs.size,
                    bytesUp = fs.sumOf { it.bytesUp },
                    bytesDown = fs.sumOf { it.bytesDown },
                    connectP50 = pct(conn, 0.50),
                    connectP95 = pct(conn, 0.95),
                    connectP99 = pct(conn, 0.99),
                    firstByteP50 = pct(fb, 0.50),
                    firstByteP95 = pct(fb, 0.95),
                    errors = fs.mapNotNull { it.error }.groupingBy { it }.eachCount()
                )
            }
            return Summary(per)
        }
        private fun pct(sorted: List<Long>, p: Double): Long {
            if (sorted.isEmpty()) return -1
            val idx = ((sorted.size - 1) * p).toInt()
            return sorted[idx]
        }
    }
}
```

- [ ] **Step 4: Run, expect pass**

```bash
./gradlew :app:test --tests "*SummaryTest*"
```

- [ ] **Step 5: Commit**

```bash
git add android/app/src/main/java/me/droid/tether/stats/Summary.kt \
        android/app/src/test/java/me/droid/tether/stats/SummaryTest.kt
git commit -m "stats: per-dest summary aggregates"
```

---

### Task 5: FrameWriter (synchronized writes to carrier)

**Files:**
- Create: `android/app/src/main/java/me/droid/tether/frame/FrameWriter.kt`

The carrier conn has many writers (every TCP/UDP stream pushing data frames). Must serialize.

- [ ] **Step 1: Implement `FrameWriter.kt`**

```kotlin
package me.droid.tether.frame

import java.io.OutputStream

class FrameWriter(private val out: OutputStream) {
    private val lock = Any()
    fun write(f: Frame) = synchronized(lock) { FrameCodec.write(out, f) }
    fun close() = synchronized(lock) { try { out.close() } catch (_: Exception) {} }
}
```

- [ ] **Step 2: Compile**

```bash
./gradlew :app:assembleDebug
```

- [ ] **Step 3: Commit**

```bash
git add android/app/src/main/java/me/droid/tether/frame/FrameWriter.kt
git commit -m "frame: synchronized writer"
```

---

### Task 6: TcpStream

**Files:**
- Create: `android/app/src/main/java/me/droid/tether/stream/TcpStream.kt`

Encapsulates one TCP stream: native Socket + read pump that emits TCP_DATA frames + write side that ingests TCP_DATA from carrier and writes to socket.

- [ ] **Step 1: Implement `TcpStream.kt`**

```kotlin
package me.droid.tether.stream

import me.droid.tether.frame.Frame
import me.droid.tether.frame.FrameType
import me.droid.tether.frame.FrameWriter
import me.droid.tether.stats.Flow
import me.droid.tether.stats.FlowRecorder
import java.net.InetSocketAddress
import java.net.Socket
import kotlin.concurrent.thread

class TcpStream(
    val streamId: Int,
    private val host: String,
    private val port: Int,
    private val writer: FrameWriter,
    private val recorder: FlowRecorder
) {
    private var socket: Socket? = null
    private val flow = Flow(streamId, "tcp", "$host:$port", System.currentTimeMillis())
    @Volatile private var closed = false
    private var firstByteMark = 0L

    /** Synchronously connect; sends OPEN_ACK or OPEN_ERR; on success starts read pump thread. */
    fun open() {
        val t0 = System.nanoTime()
        try {
            socket = Socket().apply {
                connect(InetSocketAddress(host, port), 10_000)
            }
        } catch (e: Exception) {
            flow.error = e.javaClass.simpleName + ":" + (e.message ?: "")
            flow.durationMs = (System.nanoTime() - t0) / 1_000_000
            recorder.add(flow)
            writer.write(Frame(FrameType.OPEN_ERR, streamId, (flow.error ?: "err").toByteArray()))
            return
        }
        flow.connectMs = (System.nanoTime() - t0) / 1_000_000
        firstByteMark = System.nanoTime()
        writer.write(Frame(FrameType.OPEN_ACK, streamId, ByteArray(0)))
        thread(name = "tcp-read-$streamId", isDaemon = true) { readPump() }
    }

    fun onData(data: ByteArray) {
        val s = socket ?: return
        try {
            s.getOutputStream().write(data)
            s.getOutputStream().flush()
            flow.bytesUp += data.size.toLong()
        } catch (_: Exception) {
            close()
        }
    }

    fun close() {
        if (closed) return
        closed = true
        try { socket?.close() } catch (_: Exception) {}
        flow.durationMs = System.currentTimeMillis() - flow.startedMs
        recorder.add(flow)
        writer.write(Frame(FrameType.TCP_CLOSE, streamId, ByteArray(0)))
    }

    private fun readPump() {
        val s = socket ?: return
        val buf = ByteArray(16_384)
        try {
            val ins = s.getInputStream()
            while (!closed) {
                val n = ins.read(buf)
                if (n < 0) break
                if (flow.firstByteMs < 0) {
                    flow.firstByteMs = (System.nanoTime() - firstByteMark) / 1_000_000
                }
                flow.bytesDown += n.toLong()
                writer.write(Frame(FrameType.TCP_DATA, streamId, buf.copyOfRange(0, n)))
            }
        } catch (_: Exception) {
        } finally {
            close()
        }
    }
}
```

- [ ] **Step 2: Compile**

```bash
./gradlew :app:assembleDebug
```

- [ ] **Step 3: Commit**

```bash
git add android/app/src/main/java/me/droid/tether/stream/TcpStream.kt
git commit -m "stream: tcp stream with stats"
```

---

### Task 7: UdpStream

**Files:**
- Create: `android/app/src/main/java/me/droid/tether/stream/UdpStream.kt`

UDP stream is tied to one host:port destination (frame proto = one stream per dest). Idle timeout 60s. Datagrams in both directions.

- [ ] **Step 1: Implement `UdpStream.kt`**

```kotlin
package me.droid.tether.stream

import me.droid.tether.frame.Frame
import me.droid.tether.frame.FrameType
import me.droid.tether.frame.FrameWriter
import me.droid.tether.stats.Flow
import me.droid.tether.stats.FlowRecorder
import java.net.DatagramPacket
import java.net.DatagramSocket
import java.net.InetAddress
import kotlin.concurrent.thread

class UdpStream(
    val streamId: Int,
    private val host: String,
    private val port: Int,
    private val writer: FrameWriter,
    private val recorder: FlowRecorder
) {
    private var socket: DatagramSocket? = null
    private val flow = Flow(streamId, "udp", "$host:$port", System.currentTimeMillis())
    @Volatile private var lastActiveMs = System.currentTimeMillis()
    @Volatile private var closed = false

    fun open() {
        try {
            socket = DatagramSocket().apply { soTimeout = 1_000 }
        } catch (e: Exception) {
            flow.error = e.javaClass.simpleName + ":" + (e.message ?: "")
            recorder.add(flow)
            writer.write(Frame(FrameType.OPEN_ERR, streamId, (flow.error ?: "err").toByteArray()))
            return
        }
        flow.connectMs = 0
        writer.write(Frame(FrameType.OPEN_ACK, streamId, ByteArray(0)))
        thread(name = "udp-read-$streamId", isDaemon = true) { readPump() }
    }

    fun onData(data: ByteArray) {
        val s = socket ?: return
        try {
            val addr = InetAddress.getByName(host)
            s.send(DatagramPacket(data, data.size, addr, port))
            flow.bytesUp += data.size.toLong()
            lastActiveMs = System.currentTimeMillis()
        } catch (_: Exception) {
            close()
        }
    }

    fun close() {
        if (closed) return
        closed = true
        try { socket?.close() } catch (_: Exception) {}
        flow.durationMs = System.currentTimeMillis() - flow.startedMs
        recorder.add(flow)
        writer.write(Frame(FrameType.UDP_CLOSE, streamId, ByteArray(0)))
    }

    private fun readPump() {
        val s = socket ?: return
        val buf = ByteArray(65_535)
        try {
            while (!closed) {
                val pkt = DatagramPacket(buf, buf.size)
                try {
                    s.receive(pkt)
                } catch (_: java.net.SocketTimeoutException) {
                    if (System.currentTimeMillis() - lastActiveMs > 60_000) break
                    continue
                }
                lastActiveMs = System.currentTimeMillis()
                val payload = pkt.data.copyOfRange(0, pkt.length)
                flow.bytesDown += payload.size.toLong()
                if (flow.firstByteMs < 0) {
                    flow.firstByteMs = lastActiveMs - flow.startedMs
                }
                writer.write(Frame(FrameType.UDP_DATA, streamId, payload))
            }
        } catch (_: Exception) {
        } finally {
            close()
        }
    }
}
```

- [ ] **Step 2: Compile**

```bash
./gradlew :app:assembleDebug
```

- [ ] **Step 3: Commit**

```bash
git add android/app/src/main/java/me/droid/tether/stream/UdpStream.kt
git commit -m "stream: udp stream with idle timeout"
```

---

### Task 8: StreamRegistry + FrameServer

**Files:**
- Create: `android/app/src/main/java/me/droid/tether/stream/StreamRegistry.kt`
- Create: `android/app/src/main/java/me/droid/tether/frame/FrameServer.kt`

- [ ] **Step 1: Implement `StreamRegistry.kt`**

```kotlin
package me.droid.tether.stream

import java.util.concurrent.ConcurrentHashMap

class StreamRegistry {
    private val tcp = ConcurrentHashMap<Int, TcpStream>()
    private val udp = ConcurrentHashMap<Int, UdpStream>()
    fun putTcp(id: Int, s: TcpStream) { tcp[id] = s }
    fun putUdp(id: Int, s: UdpStream) { udp[id] = s }
    fun getTcp(id: Int): TcpStream? = tcp[id]
    fun getUdp(id: Int): UdpStream? = udp[id]
    fun removeTcp(id: Int) { tcp.remove(id) }
    fun removeUdp(id: Int) { udp.remove(id) }
    fun closeAll() {
        tcp.values.forEach { it.close() }; tcp.clear()
        udp.values.forEach { it.close() }; udp.clear()
    }
}
```

- [ ] **Step 2: Implement `FrameServer.kt`**

```kotlin
package me.droid.tether.frame

import me.droid.tether.stats.FlowRecorder
import me.droid.tether.stream.StreamRegistry
import me.droid.tether.stream.TcpStream
import me.droid.tether.stream.UdpStream
import java.net.ServerSocket
import java.net.Socket
import kotlin.concurrent.thread

class FrameServer(
    private val port: Int = 7777,
    private val recorder: FlowRecorder
) {
    private var server: ServerSocket? = null

    fun start() {
        val s = ServerSocket(port)
        server = s
        thread(name = "frame-accept") {
            while (!s.isClosed) {
                val client = try { s.accept() } catch (_: Exception) { break }
                thread(name = "frame-carrier") { serve(client) }
            }
        }
    }

    fun stop() {
        try { server?.close() } catch (_: Exception) {}
    }

    private fun serve(client: Socket) {
        val writer = FrameWriter(client.getOutputStream())
        val registry = StreamRegistry()
        try {
            val ins = client.getInputStream()
            while (true) {
                val f = FrameCodec.read(ins) ?: break
                dispatch(f, writer, registry)
            }
        } catch (_: Exception) {
        } finally {
            registry.closeAll()
            writer.close()
            try { client.close() } catch (_: Exception) {}
        }
    }

    private fun dispatch(f: Frame, writer: FrameWriter, registry: StreamRegistry) {
        when (f.type) {
            FrameType.OPEN_TCP -> {
                val (host, port) = parseHostPort(f.payload)
                val s = TcpStream(f.streamId, host, port, writer, recorder)
                registry.putTcp(f.streamId, s)
                thread(name = "open-tcp-${f.streamId}", isDaemon = true) { s.open() }
            }
            FrameType.TCP_DATA -> registry.getTcp(f.streamId)?.onData(f.payload)
            FrameType.TCP_CLOSE -> {
                registry.getTcp(f.streamId)?.close()
                registry.removeTcp(f.streamId)
            }
            FrameType.OPEN_UDP -> {
                val (host, port) = parseHostPort(f.payload)
                val s = UdpStream(f.streamId, host, port, writer, recorder)
                registry.putUdp(f.streamId, s)
                s.open()
            }
            FrameType.UDP_DATA -> registry.getUdp(f.streamId)?.onData(f.payload)
            FrameType.UDP_CLOSE -> {
                registry.getUdp(f.streamId)?.close()
                registry.removeUdp(f.streamId)
            }
            FrameType.OPEN_ACK, FrameType.OPEN_ERR -> { /* server emits these, ignores inbound */ }
        }
    }
}
```

- [ ] **Step 3: Compile**

```bash
./gradlew :app:assembleDebug
```

- [ ] **Step 4: Commit**

```bash
git add android/app/src/main/java/me/droid/tether/stream/StreamRegistry.kt \
        android/app/src/main/java/me/droid/tether/frame/FrameServer.kt
git commit -m "frame: server accept loop + stream dispatch"
```

---

### Task 9: HTTP stats endpoint

**Files:**
- Create: `android/app/src/main/java/me/droid/tether/stats/StatsHttpServer.kt`

- [ ] **Step 1: Implement `StatsHttpServer.kt`**

```kotlin
package me.droid.tether.stats

import fi.iki.elonen.NanoHTTPD
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json

class StatsHttpServer(
    port: Int = 9999,
    private val recorder: FlowRecorder
) : NanoHTTPD("127.0.0.1", port) {
    private val json = Json { prettyPrint = true }

    override fun serve(session: IHTTPSession): Response {
        return when (session.uri) {
            "/stats" -> ok(json.encodeToString(recorder.snapshot()))
            "/summary" -> ok(json.encodeToString(Summary.from(recorder.snapshot())))
            else -> newFixedLengthResponse(Response.Status.NOT_FOUND, "text/plain", "not found\n")
        }
    }

    private fun ok(body: String) =
        newFixedLengthResponse(Response.Status.OK, "application/json", body)
}
```

- [ ] **Step 2: Compile**

```bash
./gradlew :app:assembleDebug
```

- [ ] **Step 3: Commit**

```bash
git add android/app/src/main/java/me/droid/tether/stats/StatsHttpServer.kt
git commit -m "stats: http endpoint /stats /summary"
```

---

### Task 10: TetherService + Activity wiring

**Files:**
- Modify: `android/app/src/main/AndroidManifest.xml` — register service
- Create: `android/app/src/main/java/me/droid/tether/TetherService.kt`
- Modify: `android/app/src/main/java/me/droid/tether/MainActivity.kt`
- Modify: `android/app/src/main/res/layout/activity_main.xml`

- [ ] **Step 1: Update Manifest — add service inside `<application>`**

Replace `AndroidManifest.xml`:

```xml
<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android">
    <uses-permission android:name="android.permission.INTERNET"/>
    <uses-permission android:name="android.permission.FOREGROUND_SERVICE"/>
    <uses-permission android:name="android.permission.FOREGROUND_SERVICE_DATA_SYNC"/>
    <uses-permission android:name="android.permission.POST_NOTIFICATIONS"/>
    <application
        android:label="@string/app_name"
        android:allowBackup="false">
        <activity android:name=".MainActivity" android:exported="true">
            <intent-filter>
                <action android:name="android.intent.action.MAIN"/>
                <category android:name="android.intent.category.LAUNCHER"/>
            </intent-filter>
        </activity>
        <service android:name=".TetherService"
            android:exported="false"
            android:foregroundServiceType="dataSync"/>
    </application>
</manifest>
```

- [ ] **Step 2: Write `TetherService.kt`**

```kotlin
package me.droid.tether

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.Service
import android.content.Intent
import android.os.Build
import android.os.IBinder
import me.droid.tether.frame.FrameServer
import me.droid.tether.stats.FlowRecorder
import me.droid.tether.stats.StatsHttpServer

class TetherService : Service() {
    companion object {
        const val CHANNEL_ID = "tether"
        val recorder = FlowRecorder(capacity = 1000)
    }

    private var frame: FrameServer? = null
    private var http: StatsHttpServer? = null

    override fun onCreate() {
        super.onCreate()
        createChannel()
        startForeground(1, buildNotification())
        frame = FrameServer(port = 7777, recorder = recorder).also { it.start() }
        http = StatsHttpServer(port = 9999, recorder = recorder).also { it.start() }
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int = START_STICKY

    override fun onDestroy() {
        frame?.stop()
        http?.stop()
        super.onDestroy()
    }

    override fun onBind(intent: Intent?): IBinder? = null

    private fun createChannel() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val nm = getSystemService(NotificationManager::class.java)
            nm.createNotificationChannel(
                NotificationChannel(CHANNEL_ID, "Tether", NotificationManager.IMPORTANCE_LOW)
            )
        }
    }

    private fun buildNotification(): Notification =
        Notification.Builder(this, CHANNEL_ID)
            .setContentTitle("Tether running")
            .setContentText("frame:7777 stats:9999")
            .setSmallIcon(android.R.drawable.stat_sys_data_bluetooth)
            .build()
}
```

- [ ] **Step 3: Update `activity_main.xml`**

```xml
<?xml version="1.0" encoding="utf-8"?>
<LinearLayout xmlns:android="http://schemas.android.com/apk/res/android"
    android:orientation="vertical"
    android:padding="16dp"
    android:layout_width="match_parent"
    android:layout_height="match_parent">
    <TextView android:id="@+id/status"
        android:text="stopped"
        android:textSize="20sp"
        android:layout_marginBottom="16dp"
        android:layout_width="match_parent"
        android:layout_height="wrap_content"/>
    <Button android:id="@+id/toggle"
        android:text="Start"
        android:layout_width="wrap_content"
        android:layout_height="wrap_content"/>
    <TextView android:id="@+id/counts"
        android:layout_marginTop="16dp"
        android:layout_width="match_parent"
        android:layout_height="wrap_content"/>
</LinearLayout>
```

- [ ] **Step 4: Update `MainActivity.kt`**

```kotlin
package me.droid.tether

import android.app.Activity
import android.content.Intent
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.widget.Button
import android.widget.TextView

class MainActivity : Activity() {
    private var running = false
    private val handler = Handler(Looper.getMainLooper())
    private lateinit var status: TextView
    private lateinit var toggle: Button
    private lateinit var counts: TextView

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_main)
        status = findViewById(R.id.status)
        toggle = findViewById(R.id.toggle)
        counts = findViewById(R.id.counts)
        toggle.setOnClickListener { onToggle() }
        startPolling()
    }

    private fun onToggle() {
        val intent = Intent(this, TetherService::class.java)
        if (running) {
            stopService(intent)
            running = false
            status.text = "stopped"
            toggle.text = "Start"
        } else {
            startForegroundService(intent)
            running = true
            status.text = "running on :7777 (stats :9999)"
            toggle.text = "Stop"
        }
    }

    private fun startPolling() {
        val tick = object : Runnable {
            override fun run() {
                if (running) {
                    val flows = TetherService.recorder.snapshot()
                    val up = flows.sumOf { it.bytesUp }
                    val dn = flows.sumOf { it.bytesDown }
                    counts.text = "flows=${flows.size}  up=${up}B  dn=${dn}B"
                }
                handler.postDelayed(this, 1000)
            }
        }
        handler.post(tick)
    }
}
```

- [ ] **Step 5: Build APK**

```bash
cd android && ./gradlew assembleDebug
```

Expected: BUILD SUCCESSFUL.

- [ ] **Step 6: Install on phone**

```bash
adb install -r app/build/outputs/apk/debug/app-debug.apk
```

Expected: `Success`.

- [ ] **Step 7: Launch app, tap Start, grant notification permission. Confirm "running on :7777" shown.**

- [ ] **Step 8: Commit**

```bash
git add android/app/src/main/AndroidManifest.xml \
        android/app/src/main/java/me/droid/tether/TetherService.kt \
        android/app/src/main/java/me/droid/tether/MainActivity.kt \
        android/app/src/main/res/layout/activity_main.xml
git commit -m "app: foreground service + UI wiring"
```

---

### Task 11: mac-shim Go module + frame codec (TDD)

**Files:**
- Create: `mac/shim/go.mod`
- Create: `mac/shim/frame/frame.go`
- Create: `mac/shim/frame/frame_test.go`

- [ ] **Step 1: Init go module**

```bash
cd mac/shim && go mod init me.droid/tether-shim
```

- [ ] **Step 2: Write failing test `frame/frame_test.go`**

```go
package frame

import (
	"bytes"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	want := Frame{Type: OpenTCP, StreamID: 42, Payload: EncodeHostPort("example.com", 443)}
	if err := Write(&buf, want); err != nil {
		t.Fatal(err)
	}
	got, err := Read(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != want.Type || got.StreamID != want.StreamID || !bytes.Equal(got.Payload, want.Payload) {
		t.Fatalf("mismatch got=%+v want=%+v", got, want)
	}
	host, port, err := ParseHostPort(got.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if host != "example.com" || port != 443 {
		t.Fatalf("hostport mismatch %s:%d", host, port)
	}
}

func TestReadEOF(t *testing.T) {
	_, err := Read(bytes.NewReader(nil))
	if err == nil {
		t.Fatal("expected EOF")
	}
}
```

- [ ] **Step 3: Run, expect fail**

```bash
cd mac/shim && go test ./frame/
```

Expected: build error (frame.go missing).

- [ ] **Step 4: Implement `frame/frame.go`**

```go
package frame

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"strconv"
)

type Type byte

const (
	OpenTCP  Type = 0x01
	TCPData  Type = 0x02
	TCPClose Type = 0x03
	OpenUDP  Type = 0x04
	UDPData  Type = 0x05
	UDPClose Type = 0x06
	OpenAck  Type = 0x07
	OpenErr  Type = 0x08
)

type Frame struct {
	Type     Type
	StreamID uint32
	Payload  []byte
}

func Write(w io.Writer, f Frame) error {
	if len(f.Payload) > 0xFFFF {
		return fmt.Errorf("payload too large")
	}
	hdr := make([]byte, 7)
	hdr[0] = byte(f.Type)
	binary.BigEndian.PutUint32(hdr[1:5], f.StreamID)
	binary.BigEndian.PutUint16(hdr[5:7], uint16(len(f.Payload)))
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	if len(f.Payload) > 0 {
		if _, err := w.Write(f.Payload); err != nil {
			return err
		}
	}
	return nil
}

func Read(r io.Reader) (Frame, error) {
	hdr := make([]byte, 7)
	if _, err := io.ReadFull(r, hdr); err != nil {
		return Frame{}, err
	}
	n := binary.BigEndian.Uint16(hdr[5:7])
	payload := make([]byte, n)
	if n > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return Frame{}, err
		}
	}
	return Frame{
		Type:     Type(hdr[0]),
		StreamID: binary.BigEndian.Uint32(hdr[1:5]),
		Payload:  payload,
	}, nil
}

func EncodeHostPort(host string, port int) []byte {
	return append(append([]byte(host), 0), []byte(strconv.Itoa(port))...)
}

func ParseHostPort(p []byte) (string, int, error) {
	i := bytes.IndexByte(p, 0)
	if i <= 0 || i >= len(p)-1 {
		return "", 0, fmt.Errorf("bad host\\0port payload")
	}
	port, err := strconv.Atoi(string(p[i+1:]))
	if err != nil {
		return "", 0, err
	}
	return string(p[:i]), port, nil
}
```

- [ ] **Step 5: Run, expect pass**

```bash
go test ./frame/
```

Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add mac/shim/go.mod mac/shim/frame/
git commit -m "mac-shim: frame codec"
```

---

### Task 12: mac-shim carrier (write mutex + read demux)

**Files:**
- Create: `mac/shim/carrier/carrier.go`

The Mac side has multiple goroutines pushing frames into the carrier. One reader goroutine demuxes inbound frames to per-stream channels.

- [ ] **Step 1: Implement `carrier/carrier.go`**

```go
package carrier

import (
	"io"
	"sync"
	"sync/atomic"

	"me.droid/tether-shim/frame"
)

type StreamSink struct {
	Frames chan frame.Frame  // OPEN_ACK, OPEN_ERR, *_DATA, *_CLOSE
	Closed chan struct{}
}

type Carrier struct {
	rw       io.ReadWriteCloser
	writeMu  sync.Mutex
	streams  sync.Map // streamID -> *StreamSink
	nextID   uint32
}

func New(rw io.ReadWriteCloser) *Carrier {
	c := &Carrier{rw: rw}
	go c.readLoop()
	return c
}

func (c *Carrier) NextStreamID() uint32 {
	return atomic.AddUint32(&c.nextID, 1)
}

func (c *Carrier) Register(id uint32) *StreamSink {
	s := &StreamSink{
		Frames: make(chan frame.Frame, 64),
		Closed: make(chan struct{}),
	}
	c.streams.Store(id, s)
	return s
}

func (c *Carrier) Unregister(id uint32) {
	if v, ok := c.streams.LoadAndDelete(id); ok {
		s := v.(*StreamSink)
		close(s.Closed)
	}
}

func (c *Carrier) Send(f frame.Frame) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return frame.Write(c.rw, f)
}

func (c *Carrier) Close() {
	c.streams.Range(func(k, v any) bool {
		close(v.(*StreamSink).Closed)
		return true
	})
	c.rw.Close()
}

func (c *Carrier) readLoop() {
	defer c.Close()
	for {
		f, err := frame.Read(c.rw)
		if err != nil {
			return
		}
		v, ok := c.streams.Load(f.StreamID)
		if !ok {
			continue
		}
		s := v.(*StreamSink)
		select {
		case s.Frames <- f:
		case <-s.Closed:
		}
	}
}
```

- [ ] **Step 2: Compile**

```bash
go build ./...
```

Expected: success.

- [ ] **Step 3: Commit**

```bash
git add mac/shim/carrier/
git commit -m "mac-shim: carrier with write mutex + read demux"
```

---

### Task 13: mac-shim SOCKS5 handler (Dial + UDP)

**Files:**
- Create: `mac/shim/socks/handler.go`

Use `github.com/things-go/go-socks5` with custom `Dial` for TCP CONNECT and a custom `AssociateHandler` for UDP ASSOCIATE.

- [ ] **Step 1: Add dependency**

```bash
cd mac/shim && go get github.com/things-go/go-socks5@latest
```

- [ ] **Step 2: Implement `socks/handler.go`**

```go
package socks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"

	"me.droid/tether-shim/carrier"
	"me.droid/tether-shim/frame"
)

type StreamConn struct {
	id     uint32
	c      *carrier.Carrier
	sink   *carrier.StreamSink
	readBuf []byte
	closed bool
}

func openTCP(c *carrier.Carrier, host string, port int) (*StreamConn, error) {
	id := c.NextStreamID()
	sink := c.Register(id)
	if err := c.Send(frame.Frame{Type: frame.OpenTCP, StreamID: id, Payload: frame.EncodeHostPort(host, port)}); err != nil {
		c.Unregister(id)
		return nil, err
	}
	select {
	case f := <-sink.Frames:
		switch f.Type {
		case frame.OpenAck:
			return &StreamConn{id: id, c: c, sink: sink}, nil
		case frame.OpenErr:
			c.Unregister(id)
			return nil, fmt.Errorf("remote: %s", string(f.Payload))
		default:
			c.Unregister(id)
			return nil, fmt.Errorf("unexpected frame type 0x%02x during open", byte(f.Type))
		}
	case <-time.After(15 * time.Second):
		c.Unregister(id)
		return nil, errors.New("open timeout")
	}
}

func (s *StreamConn) Read(p []byte) (int, error) {
	if len(s.readBuf) > 0 {
		n := copy(p, s.readBuf)
		s.readBuf = s.readBuf[n:]
		return n, nil
	}
	for {
		select {
		case f, ok := <-s.sink.Frames:
			if !ok {
				return 0, io.EOF
			}
			switch f.Type {
			case frame.TCPData:
				n := copy(p, f.Payload)
				if n < len(f.Payload) {
					s.readBuf = f.Payload[n:]
				}
				return n, nil
			case frame.TCPClose:
				return 0, io.EOF
			default:
				continue
			}
		case <-s.sink.Closed:
			return 0, io.EOF
		}
	}
}

func (s *StreamConn) Write(p []byte) (int, error) {
	if s.closed {
		return 0, io.ErrClosedPipe
	}
	const max = 0xFFFF
	for off := 0; off < len(p); {
		end := off + max
		if end > len(p) {
			end = len(p)
		}
		if err := s.c.Send(frame.Frame{Type: frame.TCPData, StreamID: s.id, Payload: p[off:end]}); err != nil {
			return off, err
		}
		off = end
	}
	return len(p), nil
}

func (s *StreamConn) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	_ = s.c.Send(frame.Frame{Type: frame.TCPClose, StreamID: s.id, Payload: nil})
	s.c.Unregister(s.id)
	return nil
}

func (s *StreamConn) LocalAddr() net.Addr  { return &net.TCPAddr{} }
func (s *StreamConn) RemoteAddr() net.Addr { return &net.TCPAddr{} }
func (s *StreamConn) SetDeadline(time.Time) error      { return nil }
func (s *StreamConn) SetReadDeadline(time.Time) error  { return nil }
func (s *StreamConn) SetWriteDeadline(time.Time) error { return nil }

// Dial returns a go-socks5-compatible Dial func.
func Dial(c *carrier.Carrier) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(_ context.Context, _ string, addr string) (net.Conn, error) {
		host, portStr, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		port, err := strconv.Atoi(portStr)
		if err != nil {
			return nil, err
		}
		return openTCP(c, host, port)
	}
}
```

- [ ] **Step 3: Compile**

```bash
go build ./...
```

Expected: success.

- [ ] **Step 4: Commit**

```bash
git add mac/shim/go.mod mac/shim/go.sum mac/shim/socks/
git commit -m "mac-shim: SOCKS5 TCP CONNECT via frame protocol"
```

---

### Task 14: mac-shim UDP ASSOCIATE handler

**Files:**
- Create: `mac/shim/socks/udp.go`

`go-socks5` library handles UDP ASSOCIATE replies but the data plane needs custom routing. Easier path: skip the library's UDP and implement a small UDP relay that maps `(client_src, dst_addr)` → frame stream.

- [ ] **Step 1: Implement `socks/udp.go`**

```go
package socks

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"me.droid/tether-shim/carrier"
	"me.droid/tether-shim/frame"
)

// SOCKS5 UDP datagram header:
// +----+------+------+----------+----------+----------+
// |RSV | FRAG | ATYP | DST.ADDR | DST.PORT |   DATA   |
// +----+------+------+----------+----------+----------+
// | 2  |  1   |  1   | Variable |    2     | Variable |
// +----+------+------+----------+----------+----------+

func parseUDPHeader(b []byte) (host string, port int, payloadOff int, err error) {
	if len(b) < 10 {
		return "", 0, 0, errors.New("udp packet too short")
	}
	if b[2] != 0 {
		return "", 0, 0, errors.New("udp fragmentation unsupported")
	}
	atyp := b[3]
	switch atyp {
	case 0x01: // ipv4
		if len(b) < 4+4+2 {
			return "", 0, 0, errors.New("ipv4 truncated")
		}
		host = net.IP(b[4:8]).String()
		port = int(b[8])<<8 | int(b[9])
		return host, port, 10, nil
	case 0x03: // domain
		ln := int(b[4])
		if len(b) < 5+ln+2 {
			return "", 0, 0, errors.New("domain truncated")
		}
		host = string(b[5 : 5+ln])
		port = int(b[5+ln])<<8 | int(b[6+ln])
		return host, port, 7 + ln, nil
	case 0x04: // ipv6
		if len(b) < 4+16+2 {
			return "", 0, 0, errors.New("ipv6 truncated")
		}
		host = net.IP(b[4:20]).String()
		port = int(b[20])<<8 | int(b[21])
		return host, port, 22, nil
	}
	return "", 0, 0, fmt.Errorf("bad atyp %d", atyp)
}

func encodeUDPHeader(host string, port int, data []byte) []byte {
	ip := net.ParseIP(host).To4()
	if ip == nil {
		// fall back to domain encoding
		hb := []byte(host)
		out := make([]byte, 7+len(hb)+len(data))
		out[3] = 0x03
		out[4] = byte(len(hb))
		copy(out[5:], hb)
		out[5+len(hb)] = byte(port >> 8)
		out[6+len(hb)] = byte(port)
		copy(out[7+len(hb):], data)
		return out
	}
	out := make([]byte, 10+len(data))
	out[3] = 0x01
	copy(out[4:8], ip)
	out[8] = byte(port >> 8)
	out[9] = byte(port)
	copy(out[10:], data)
	return out
}

type udpAssoc struct {
	c        *carrier.Carrier
	relay    *net.UDPConn
	clientMu sync.Mutex
	client   *net.UDPAddr // last seen client addr
	streams  sync.Map     // dst "host:port" -> *udpStream
}

type udpStream struct {
	id      uint32
	host    string
	port    int
	sink    *carrier.StreamSink
	lastUse time.Time
}

// RunUDPAssociate binds a UDP relay socket on 127.0.0.1, returns its addr
// and a Cleanup() to tear down all streams + the relay socket.
// Caller is responsible for waiting on the SOCKS5 control conn EOF and calling Cleanup.
func RunUDPAssociate(c *carrier.Carrier) (*net.UDPAddr, func(), error) {
	relay, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		return nil, nil, err
	}
	a := &udpAssoc{c: c, relay: relay}
	go a.pumpFromClient()

	cleanup := func() {
		relay.Close()
		a.streams.Range(func(_, v any) bool {
			s := v.(*udpStream)
			c.Send(frame.Frame{Type: frame.UDPClose, StreamID: s.id})
			c.Unregister(s.id)
			return true
		})
	}
	return relay.LocalAddr().(*net.UDPAddr), cleanup, nil
}

func (a *udpAssoc) pumpFromClient() {
	buf := make([]byte, 65535)
	for {
		n, src, err := a.relay.ReadFromUDP(buf)
		if err != nil {
			return
		}
		host, port, off, err := parseUDPHeader(buf[:n])
		if err != nil {
			continue
		}
		a.clientMu.Lock()
		a.client = src
		a.clientMu.Unlock()
		key := host + ":" + strconv.Itoa(port)
		v, ok := a.streams.Load(key)
		var s *udpStream
		if !ok {
			id := a.c.NextStreamID()
			sink := a.c.Register(id)
			if err := a.c.Send(frame.Frame{Type: frame.OpenUDP, StreamID: id, Payload: frame.EncodeHostPort(host, port)}); err != nil {
				a.c.Unregister(id)
				continue
			}
			// Wait briefly for OPEN_ACK
			select {
			case f := <-sink.Frames:
				if f.Type != frame.OpenAck {
					a.c.Unregister(id)
					continue
				}
			case <-time.After(5 * time.Second):
				a.c.Unregister(id)
				continue
			}
			s = &udpStream{id: id, host: host, port: port, sink: sink, lastUse: time.Now()}
			a.streams.Store(key, s)
			go a.pumpFromUpstream(s)
		} else {
			s = v.(*udpStream)
			s.lastUse = time.Now()
		}
		_ = a.c.Send(frame.Frame{Type: frame.UDPData, StreamID: s.id, Payload: buf[off:n]})
	}
}

func (a *udpAssoc) pumpFromUpstream(s *udpStream) {
	for {
		select {
		case f, ok := <-s.sink.Frames:
			if !ok {
				return
			}
			switch f.Type {
			case frame.UDPData:
				a.clientMu.Lock()
				client := a.client
				a.clientMu.Unlock()
				if client == nil {
					continue
				}
				wrapped := encodeUDPHeader(s.host, s.port, f.Payload)
				_, _ = a.relay.WriteToUDP(wrapped, client)
			case frame.UDPClose:
				return
			}
		case <-s.sink.Closed:
			return
		}
	}
}
```

- [ ] **Step 2: Compile**

```bash
go build ./...
```

- [ ] **Step 3: Commit**

```bash
git add mac/shim/socks/udp.go
git commit -m "mac-shim: SOCKS5 UDP ASSOCIATE relay"
```

---

### Task 15: mac-shim main.go (wire it all up)

**Files:**
- Create: `mac/shim/main.go`

`go-socks5` doesn't natively expose a UDP-ASSOCIATE override of the depth we need. Simplest: implement SOCKS5 protocol directly in our main loop (only ~100 LOC: greeting, request, dispatch).

- [ ] **Step 1: Implement `main.go`**

```go
package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"strconv"
	"time"

	"me.droid/tether-shim/carrier"
	"me.droid/tether-shim/socks"
)

var (
	listen = flag.String("listen", "127.0.0.1:1080", "SOCKS5 listen addr")
	phone  = flag.String("phone", "127.0.0.1:7777", "phone frame server (via adb forward)")
)

func main() {
	flag.Parse()

	log.Printf("dialing phone %s", *phone)
	conn, err := net.DialTimeout("tcp", *phone, 5*time.Second)
	if err != nil {
		log.Fatalf("dial phone: %v", err)
	}
	c := carrier.New(conn)
	log.Printf("carrier up")

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	log.Printf("SOCKS5 listening on %s", *listen)

	for {
		client, err := ln.Accept()
		if err != nil {
			log.Printf("accept: %v", err)
			return
		}
		go serve(client, c)
	}
}

func serve(client net.Conn, c *carrier.Carrier) {
	defer client.Close()

	// Greeting
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(client, hdr); err != nil {
		return
	}
	if hdr[0] != 0x05 {
		return
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(client, methods); err != nil {
		return
	}
	client.Write([]byte{0x05, 0x00})

	// Request
	req := make([]byte, 4)
	if _, err := io.ReadFull(client, req); err != nil {
		return
	}
	if req[0] != 0x05 {
		return
	}
	cmd := req[1]
	atyp := req[3]
	host, port, err := readAddr(client, atyp)
	if err != nil {
		return
	}

	switch cmd {
	case 0x01: // CONNECT
		dial := socks.Dial(c)
		upstream, err := dial(nil, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			client.Write(reply(0x05, "0.0.0.0", 0)) // host unreachable
			return
		}
		client.Write(reply(0x00, "0.0.0.0", 0))
		go pipe(client, upstream)
		pipe(upstream, client)

	case 0x03: // UDP ASSOCIATE
		bind, cleanup, err := socks.RunUDPAssociate(c)
		if err != nil {
			client.Write(reply(0x01, "0.0.0.0", 0))
			return
		}
		client.Write(reply(0x00, bind.IP.String(), bind.Port))
		// Block until ctrl conn closes (single reader: this goroutine).
		io.Copy(io.Discard, client)
		cleanup()

	default:
		client.Write(reply(0x07, "0.0.0.0", 0)) // command not supported
	}
}

func readAddr(r io.Reader, atyp byte) (string, int, error) {
	switch atyp {
	case 0x01:
		buf := make([]byte, 6)
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", 0, err
		}
		return net.IP(buf[:4]).String(), int(binary.BigEndian.Uint16(buf[4:6])), nil
	case 0x03:
		ln := make([]byte, 1)
		if _, err := io.ReadFull(r, ln); err != nil {
			return "", 0, err
		}
		buf := make([]byte, int(ln[0])+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", 0, err
		}
		return string(buf[:ln[0]]), int(binary.BigEndian.Uint16(buf[ln[0]:])), nil
	case 0x04:
		buf := make([]byte, 18)
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", 0, err
		}
		return net.IP(buf[:16]).String(), int(binary.BigEndian.Uint16(buf[16:18])), nil
	}
	return "", 0, fmt.Errorf("bad atyp %d", atyp)
}

func reply(rep byte, bindHost string, bindPort int) []byte {
	ip := net.ParseIP(bindHost).To4()
	if ip == nil {
		ip = net.IPv4(0, 0, 0, 0).To4()
	}
	out := make([]byte, 10)
	out[0] = 0x05
	out[1] = rep
	out[2] = 0x00
	out[3] = 0x01
	copy(out[4:8], ip)
	out[8] = byte(bindPort >> 8)
	out[9] = byte(bindPort)
	return out
}

func pipe(dst io.Writer, src io.Reader) {
	io.Copy(dst, src)
	if c, ok := dst.(io.Closer); ok {
		c.Close()
	}
}
```

- [ ] **Step 2: Build**

```bash
cd mac/shim && go build -o ../tether-shim .
```

Expected: produces `mac/tether-shim` binary.

- [ ] **Step 3: Commit**

```bash
git add mac/shim/main.go mac/tether-shim
git commit -m "mac-shim: main loop with SOCKS5 protocol + UDP ASSOCIATE wiring"
```

---

### Task 16: Mac wrapper script + hev config

**Files:**
- Create: `mac/hev-config.yaml`
- Create: `mac/tether.sh`
- Create: `.gitignore` to exclude binary if rebuilt later (optional)

- [ ] **Step 1: Write `mac/hev-config.yaml`**

```yaml
tunnel:
  name: utun9
  mtu: 1500
  ipv4: 198.18.0.1
socks5:
  address: 127.0.0.1
  port: 1080
  udp: udp
misc:
  log-level: warn
  log-file: /tmp/hev.log
```

- [ ] **Step 2: Write `mac/tether.sh`**

```bash
#!/usr/bin/env bash
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
TUN=utun9
FRAME_PORT=7777
STATS_PORT=9999

cleanup() {
    echo ">> teardown"
    sudo pkill -f hev-socks5-tunnel || true
    pkill -f tether-shim || true
    adb forward --remove tcp:${FRAME_PORT} 2>/dev/null || true
    adb forward --remove tcp:${STATS_PORT} 2>/dev/null || true
    sudo route -n delete -net 0.0.0.0/1 -interface ${TUN} 2>/dev/null || true
    sudo route -n delete -net 128.0.0.0/1 -interface ${TUN} 2>/dev/null || true
}
trap cleanup EXIT INT TERM

echo ">> adb forward"
adb forward tcp:${FRAME_PORT} tcp:${FRAME_PORT}
adb forward tcp:${STATS_PORT} tcp:${STATS_PORT}

echo ">> start mac-shim (SOCKS5 -> frame proto)"
"${DIR}/tether-shim" -listen 127.0.0.1:1080 -phone 127.0.0.1:${FRAME_PORT} &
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
```

- [ ] **Step 3: chmod**

```bash
chmod +x mac/tether.sh
```

- [ ] **Step 4: Commit**

```bash
git add mac/hev-config.yaml mac/tether.sh
git commit -m "mac: tether wrapper script + hev config"
```

---

### Task 17: End-to-end validation

**Files:** none (validation)

- [ ] **Step 1: Start phone app, tap Start.**

- [ ] **Step 2: Run wrapper on Mac**

```bash
./mac/tether.sh
```

Expected: `>> ready` line. No errors. Phone app shows incoming carrier connection.

- [ ] **Step 3: Verify TCP**

```bash
curl -v https://1.1.1.1
```

Expected: HTTP 200.

- [ ] **Step 4: Verify UDP/DNS**

```bash
dig @1.1.1.1 google.com
```

Expected: A record.

- [ ] **Step 5: Verify stats**

```bash
curl -s http://localhost:9999/stats | jq '.[0]'
curl -s http://localhost:9999/summary | jq
```

Expected: flow records w/ non-zero `connectMs`, dest aggregates w/ percentiles.

- [ ] **Step 6: Verify L3/L4 indistinguishability claim**

From a server we control or a public reflector:
- TTL on inbound packets = phone's default (Linux: arrives as 64 minus hops to server)
- TCP fingerprint: capture SYN with `tcpdump`/`tshark` from the server side, run through `p0f` — should match Android, not macOS.

Document the captured fingerprints.

- [ ] **Step 7: Run benchmarks (compare against Phase 0 numbers)**

```bash
ping -c 20 1.1.1.1
curl -o /dev/null -w "%{speed_download}\n" -s https://speed.cloudflare.com/__down?bytes=10000000
```

- [ ] **Step 8: Inspect summary for diagnostic findings**

Compare `connectP95`, `firstByteP95` per dest against expectations. Note outliers — these explain the slowness diagnosis.

- [ ] **Step 9: Write findings**

Create `docs/superpowers/specs/2026-05-11-final-results.md` with:
- Phase 0 baseline numbers
- Final numbers (custom path)
- Top diagnostic findings from `/summary`
- L3/L4 fingerprint capture results
- Conclusion on root cause

- [ ] **Step 10: Commit**

```bash
git add docs/superpowers/specs/2026-05-11-final-results.md
git commit -m "results: end-to-end validation + diagnostic findings"
```

---

## Done criteria

- All unit tests pass (Kotlin + Go).
- `./mac/tether.sh` brings up working tether (TCP + UDP/DNS).
- `/stats` and `/summary` return populated JSON.
- L3/L4 fingerprint from external observer matches phone, not Mac.
- Final results doc committed with conclusion on slowness root cause.
