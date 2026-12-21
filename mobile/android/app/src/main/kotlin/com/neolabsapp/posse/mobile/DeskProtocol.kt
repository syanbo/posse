package com.neolabsapp.posse.mobile

import java.io.ByteArrayOutputStream
import java.nio.ByteBuffer
import javax.crypto.Cipher
import javax.crypto.spec.GCMParameterSpec
import javax.crypto.spec.SecretKeySpec

// 远程桌面纯协议内核（零 Android Framework 依赖，供 DeskSession 与 JVM Golden Vectors 单测共用）。
// 包格式与序号处理照 ios/Runner/DeskProtocol.swift 与 internal/desk，跨端改动须同步通过黄金样本校验。

internal const val DESK_PACKET_LIMIT = 1200
internal const val DESK_DIR_TO_MAC: Byte = 0
internal const val DESK_DIR_TO_MOBILE: Byte = 1
internal const val DESK_KIND_HELLO = 1
internal const val DESK_KIND_VIDEO = 2
internal const val DESK_KIND_REPORT = 3
internal const val DESK_KIND_INPUT = 4
internal const val DESK_KIND_KEYFRAME = 5
internal const val DESK_KIND_BEAT = 6
internal const val DESK_KIND_NACK = 7
internal const val DESK_KIND_TAIL = 8
internal const val DESK_KIND_PARITY = 9

/// 一个补发请求最多点这么多个序号（u16），远小于包长上限
internal const val DESK_NACK_MAX = 64

/// 一次缺这么多以上不点名补发，当成断档直接要关键帧
internal const val DESK_NACK_WINDOW = 512
internal const val DESK_PARITY_CACHE_SIZE = 512
internal const val DESK_PARITY_BLOCK_CAP = 32
internal const val DESK_PARITY_GRACE = 0.002
internal const val DESK_REORDER_GRACE = 0.003
internal const val DESK_BACKUP_NACK_DELAY = 0.003
internal const val DESK_REFRESH_GAP = 0.035
const val DESK_RELAY_TOKEN_LEN = 16

internal fun deskBeU16(b: ByteArray, off: Int): Int =
    ((b[off].toInt() and 0xff) shl 8) or (b[off + 1].toInt() and 0xff)

internal fun deskBeU32(b: ByteArray, off: Int): Long =
    ((b[off].toLong() and 0xff) shl 24) or
        ((b[off + 1].toLong() and 0xff) shl 16) or
        ((b[off + 2].toLong() and 0xff) shl 8) or
        (b[off + 3].toLong() and 0xff)

internal fun deskBeU64(b: ByteArray, off: Int): Long {
    var v = 0L
    for (i in 0 until 8) v = (v shl 8) or (b[off + i].toLong() and 0xff)
    return v
}

internal fun deskNonce(dir: Byte, counter: Long): ByteArray {
    val n = ByteArray(12)
    n[0] = dir
    for (i in 0 until 8) n[4 + i] = (counter ushr (56 - 8 * i)).toByte()
    return n
}

internal fun deskSealPacket(
    cipher: Cipher,
    key: SecretKeySpec,
    dir: Byte,
    kind: Int,
    counter: Long,
    plain: ByteArray,
): ByteArray? {
    val total = 9 + plain.size + 16
    if (total > DESK_PACKET_LIMIT) return null
    return try {
        val out = ByteArray(total)
        out[0] = kind.toByte()
        for (i in 0 until 8) out[1 + i] = (counter ushr (56 - 8 * i)).toByte()
        cipher.init(Cipher.ENCRYPT_MODE, key, GCMParameterSpec(128, deskNonce(dir, counter)))
        cipher.updateAAD(byteArrayOf(kind.toByte()))
        cipher.doFinal(plain, 0, plain.size, out, 9)
        out
    } catch (_: Exception) {
        null
    }
}

internal fun deskOpenPacket(
    cipher: Cipher,
    key: SecretKeySpec,
    dir: Byte,
    buf: ByteArray,
    count: Int = buf.size,
): Triple<Int, Long, ByteArray>? {
    if (count < 1 + 8 + 16 || count > DESK_PACKET_LIMIT) return null
    val kind = buf[0].toInt() and 0xff
    val counter = deskBeU64(buf, 1)
    return try {
        cipher.init(Cipher.DECRYPT_MODE, key, GCMParameterSpec(128, deskNonce(dir, counter)))
        cipher.updateAAD(byteArrayOf(kind.toByte()))
        Triple(kind, counter, cipher.doFinal(buf, 9, count - 9))
    } catch (_: Exception) {
        null
    }
}

/// 1024 位滑动窗口，和 WireGuard 一样：乱序照收，重复的和落在窗口前的丢掉。
internal class DeskReplay {
    private var last = 0L
    private var bits = LongArray(16)

    fun reset() {
        last = 0
        bits = LongArray(16)
    }

    fun accept(n: Long): Boolean {
        if (n == 0L) return false
        if (last == 0L) {
            last = n
            bits[0] = 1
            return true
        }
        if (java.lang.Long.compareUnsigned(n, last) > 0) {
            val shift = n - last
            if (java.lang.Long.compareUnsigned(shift, 1024) >= 0) bits = LongArray(16) else shift(shift.toInt())
            last = n
            bits[0] = bits[0] or 1
            return true
        }
        val back = last - n
        if (java.lang.Long.compareUnsigned(back, 1024) >= 0) return false
        val index = (back / 64).toInt()
        val bit = (back % 64).toInt()
        if (bits[index] and (1L shl bit) != 0L) return false
        bits[index] = bits[index] or (1L shl bit)
        return true
    }

    private fun shift(n: Int) {
        val words = n / 64
        val b = n % 64
        val next = LongArray(16)
        // 位号是离 last 的距离：last 前进 n，每一位往高处挪 n
        for (i in words until 16) {
            val from = i - words
            next[i] = bits[from] shl b
            if (b != 0 && from > 0) next[i] = next[i] or (bits[from - 1] ushr (64 - b))
        }
        bits = next
    }
}

/// 码率照 Moonlight：按 250 ms 分桶记字节，平均只取最近 2 秒里已经满了的桶，峰值看 10 秒。
internal class DeskRate {
    private val bucket = 0.25
    private val count = 40
    private val index = LongArray(count) { -1 }
    private val bytes = LongArray(count)

    fun add(n: Int, at: Double) {
        val i = (at / bucket).toLong()
        val slot = (i % count).toInt()
        if (index[slot] != i) {
            index[slot] = i
            bytes[slot] = 0
        }
        bytes[slot] += n.toLong()
    }

    fun average(at: Double): Double {
        val current = (at / bucket).toLong()
        val span = (2 / bucket).toLong()
        var sum = 0L
        for (i in (current - span) until current) {
            val slot = (i % count).toInt()
            if (index[slot] == i) sum += bytes[slot]
        }
        return sum * 8.0 / 2
    }

    fun peak(at: Double): Double {
        val current = (at / bucket).toLong()
        var most = 0L
        for (s in 0 until count) {
            if (index[s] in 0 until current && current - index[s] <= count) most = maxOf(most, bytes[s])
        }
        return most * 8.0 / bucket
    }

    fun reset() {
        index.fill(-1)
        bytes.fill(0)
    }
}

internal class DeskShown(
    val fps: Double = -1.0,
    val received: Double = 0.0,
    val bitrate: Double = 0.0,
    val peak: Double = 0.0,
    val still: Boolean = false,
    val decodeMs: Double = 0.0,
)

internal class AccessUnit(
    val nals: List<ByteArray>,
    val frame: Long,
    val key: Boolean,
    val ltr: Boolean = false,
    val recovery: Boolean = false,
    var silent: Boolean = false,
)

internal fun deskNalType(nal: ByteArray): Int = if (nal.isEmpty()) 0 else (nal[0].toInt() shr 1) and 0x3f

/// HEVC 的 RTP 拆包（RFC 7798，只有单 NAL 和 FU）。一帧里序号断了就整帧丢掉。
internal class HevcDepacketizer {
    private var frame = 0L
    private var key = false
    private var ltr = false
    private var recovery = false
    private var expect = 0
    private var have = false
    private var broken = false
    private var seenFrameStart = false
    private var nals = ArrayList<ByteArray>()
    private var fu: ByteArrayOutputStream? = null

    fun clearFrame() {
        have = false
        broken = false
        nals = ArrayList()
        fu = null
    }

    fun reset() {
        clearFrame()
        seenFrameStart = false
    }

    fun push(plain: ByteArray): AccessUnit? {
        if (plain.size < 29) return null
        val key = plain[0].toInt() and 1 != 0
        val ltr = plain[0].toInt() and 2 != 0
        val recovery = plain[0].toInt() and 4 != 0
        val frameStart = plain[0].toInt() and 8 != 0
        if (frameStart) seenFrameStart = true
        val number = deskBeU64(plain, 1)
        val seq = deskBeU16(plain, 19)
        val marker = plain[18].toInt() and 0x80 != 0
        if (!have || number != frame) {
            frame = number
            this.key = key
            this.ltr = ltr
            this.recovery = recovery
            expect = seq
            have = true
            broken = seenFrameStart && !frameStart
            nals = ArrayList()
            fu = null
        } else if (seq != expect) {
            broken = true
            fu = null
            nals = ArrayList()
            expect = seq
            return null
        }
        expect = (expect + 1) and 0xffff
        take(plain, 29)
        if (!marker) return null
        have = false
        if (broken || fu != null) return null
        return AccessUnit(nals.filter { it.isNotEmpty() }, frame, this.key, this.ltr, this.recovery)
    }

    private fun take(p: ByteArray, off: Int) {
        val len = p.size - off
        if (len >= 3 && ((p[off].toInt() shr 1) and 0x3f) == 49) {
            val h = p[off + 2].toInt()
            val start = h and 0x80 != 0
            val end = h and 0x40 != 0
            if (start) {
                fu = ByteArrayOutputStream(len * 4)
            } else if (fu == null) {
                // 这一帧的开头已经丢了，拼出来也是花的。
                broken = true
                return
            }
            fu!!.write(p, off + 3, len - 3)
            if (end && !broken) {
                val body = fu!!.toByteArray()
                val nal = ByteArray(body.size + 2)
                nal[0] = ((p[off].toInt() and 0x81) or ((h and 0x3f) shl 1)).toByte()
                nal[1] = p[off + 1]
                System.arraycopy(body, 0, nal, 2, body.size)
                nals.add(nal)
                fu = null
            }
            return
        }
        if (len > 0) nals.add(p.copyOfRange(off, p.size))
    }
}

internal class DeskMiss(val found: Double, var graceUntil: Double = 0.0) {
    var firstAsk = 0.0
    var lastAsk = 0.0
    var asked = 0
}

internal class DeskParityBlock(
    val baseSeq: Int,
    val count: Int,
    val lenXor: Int,
    val bodyXor: ByteArray,
)

internal data class DeskBeatInfo(
    val timestamp: Long,
    val inputAck: Long,
    val echoMonoUs: Long?,
    val holdUs: Long?,
)

internal fun deskParseParityBlock(plain: ByteArray): DeskParityBlock? {
    if (plain.size < 6) return null
    val baseSeq = deskBeU16(plain, 0)
    val count = plain[2].toInt() and 0xff
    if (count < 1 || count > 10) return null
    return DeskParityBlock(
        baseSeq = baseSeq,
        count = count,
        lenXor = deskBeU16(plain, 4),
        bodyXor = plain.copyOfRange(6, plain.size),
    )
}

internal fun deskEncodeReport(
    highest: Long,
    loss: Long,
    packets: Long,
    queueUs: Long?,
    gapUs: Long,
    monoUs: Long,
    ackFrame: Long,
): ByteArray {
    val raw = ByteBuffer.allocate(8 + 4 + 4 + 8 + 8 + 4 + 8 + 8)
    raw.putLong(highest)
    raw.putInt(loss.toInt())
    raw.putInt(packets.toInt())
    // 排队延迟（微秒），后面的 1 表示这个字段有效：旧版手机这两格是 0
    raw.putLong(queueUs ?: 0L)
    raw.putLong(if (queueUs == null) 0L else 1L)
    raw.putInt(gapUs.toInt())
    raw.putLong(monoUs)
    raw.putLong(ackFrame)
    return raw.array()
}

internal fun deskDecodeBeat(plain: ByteArray): DeskBeatInfo? {
    if (plain.size < 16) return null
    val ts = deskBeU64(plain, 0)
    val ack = deskBeU64(plain, 8)
    if (plain.size >= 28) {
        return DeskBeatInfo(ts, ack, deskBeU64(plain, 16), deskBeU32(plain, 24))
    }
    return DeskBeatInfo(ts, ack, null, null)
}

internal fun deskEncodeRefreshKeyframe(rttMs: Int): ByteArray {
    val clamped = rttMs.coerceIn(1, 1000)
    return byteArrayOf(1, (clamped shr 8).toByte(), (clamped and 0xff).toByte())
}

internal fun deskEncodeNack(seqs: List<Int>, start: Int = 0, end: Int = seqs.size): ByteArray {
    val raw = ByteArray((end - start) * 2)
    for (i in start until end) {
        raw[(i - start) * 2] = (seqs[i] shr 8).toByte()
        raw[(i - start) * 2 + 1] = seqs[i].toByte()
    }
    return raw
}

internal fun deskRelayRegister(token: ByteArray): ByteArray =
    byteArrayOf(0x48, 0x52, 0x59, 0x31, 2) + token

internal fun deskRelayProbe(): ByteArray {
    val probe = ByteArray(24)
    byteArrayOf(0x48, 0x52, 0x59, 0x31, 0x03).copyInto(probe)
    return probe
}

internal fun deskRelayPunch(): ByteArray =
    byteArrayOf(0x48, 0x52, 0x59, 0x31, 0x05)

internal fun deskIsRelayControl(buf: ByteArray, len: Int = buf.size): Boolean =
    len >= 4 &&
        buf[0] == 0x48.toByte() &&
        buf[1] == 0x52.toByte() &&
        buf[2] == 0x59.toByte() &&
        buf[3] == 0x31.toByte()

/// 解析中转 ProbeReply（IPv4 11B 或 IPv6 23B），返回 "host:port" 文本；非合法回包返回 null。
internal fun deskParseRelayProbeReply(buf: ByteArray, len: Int = buf.size): String? {
    if (!deskIsRelayControl(buf, len) || len < 5 || buf[4] != 0x83.toByte()) return null
    if (len == 11) {
        val port = deskBeU16(buf, 9)
        return "${buf[5].toInt() and 0xff}.${buf[6].toInt() and 0xff}.${buf[7].toInt() and 0xff}.${buf[8].toInt() and 0xff}:$port"
    }
    if (len == 23) {
        val port = deskBeU16(buf, 21)
        val addr = deskFormatIPv6(buf, 5)
        return "[$addr]:$port"
    }
    return null
}

/// 按 RFC 5952 规范压缩格式输出 IPv6 地址，与 Go netip.Addr / POSIX inet_ntop 一致。
private fun deskFormatIPv6(buf: ByteArray, off: Int): String {
    val g = IntArray(8) { i -> deskBeU16(buf, off + i * 2) }
    var bestStart = -1
    var bestLen = 0
    var curStart = -1
    var curLen = 0
    for (i in 0 until 8) {
        if (g[i] == 0) {
            if (curStart == -1) curStart = i
            curLen++
            if (curLen > bestLen) {
                bestStart = curStart
                bestLen = curLen
            }
        } else {
            curStart = -1
            curLen = 0
        }
    }
    if (bestLen < 2) {
        return g.joinToString(":") { it.toString(16) }
    }
    val sb = StringBuilder()
    var i = 0
    while (i < 8) {
        if (i == bestStart) {
            sb.append("::")
            i += bestLen
            continue
        }
        if (sb.isNotEmpty() && sb.last() != ':') sb.append(':')
        sb.append(g[i].toString(16))
        i++
    }
    return sb.toString()
}
