package com.neolabsapp.posse.mobile

import android.media.MediaCodec
import android.media.MediaCodecList
import android.media.MediaFormat
import android.os.Build
import android.os.Handler
import android.os.HandlerThread
import android.view.Surface
import java.net.DatagramPacket
import java.net.DatagramSocket
import java.net.Inet4Address
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.SocketTimeoutException
import java.util.concurrent.CountDownLatch
import java.util.concurrent.atomic.AtomicBoolean
import javax.crypto.Cipher
import javax.crypto.spec.SecretKeySpec

// 包格式、序号处理和统计口径与 DeskProtocol.kt / DeskReceiverCore.kt 及 ios/Runner/Desk*.swift 保持一致。

class DeskException(val code: String, message: String) : Exception(message)

private fun now(): Double = System.nanoTime() / 1e9

private fun monoUs(): Long = System.nanoTime() / 1000L

private fun sameAddr(a: InetSocketAddress, b: InetSocketAddress): Boolean =
    a.port == b.port && a.address == b.address

/// "host:port" 形式的地址（中转、打洞）。会查 DNS，不能在主线程调。
fun deskResolveHostPort(text: String): InetSocketAddress? {
    val colon = text.lastIndexOf(':')
    if (colon <= 0) return null
    val port = text.substring(colon + 1).toIntOrNull() ?: return null
    return deskResolve(text.substring(0, colon), port)
}

/// 只要 IPv4：Mac 那头的 UDP 只开在 IPv4 上。
fun deskResolve(host: String, port: Int): InetSocketAddress? {
    if (port <= 0 || port >= 65536) return null
    return try {
        val addr = InetAddress.getAllByName(host).firstOrNull { it is Inet4Address } ?: return null
        InetSocketAddress(addr, port)
    } catch (e: Exception) {
        null
    }
}

/// SPS 里的画面宽高，配置解码器用。读不出来时给个常见值，硬解会按码流自己改。
private fun spsSize(sps: ByteArray): Pair<Int, Int> {
    try {
        // 去掉防竞争字节 00 00 03
        val raw = java.io.ByteArrayOutputStream(sps.size)
        var zeros = 0
        for (i in 2 until sps.size) {
            val b = sps[i].toInt() and 0xff
            if (zeros >= 2 && b == 3) {
                zeros = 0
                continue
            }
            zeros = if (b == 0) zeros + 1 else 0
            raw.write(b)
        }
        val r = BitReader(raw.toByteArray())
        r.skip(4)
        val maxSub = r.bits(3)
        r.skip(1)
        r.skip(88 + 8)
        val profilePresent = BooleanArray(maxSub)
        val levelPresent = BooleanArray(maxSub)
        for (i in 0 until maxSub) {
            profilePresent[i] = r.bits(1) == 1
            levelPresent[i] = r.bits(1) == 1
        }
        if (maxSub > 0) for (i in maxSub until 8) r.skip(2)
        for (i in 0 until maxSub) {
            if (profilePresent[i]) r.skip(88)
            if (levelPresent[i]) r.skip(8)
        }
        r.ue()
        if (r.ue() == 3) r.skip(1)
        val w = r.ue()
        val h = r.ue()
        if (w in 16..8192 && h in 16..8192) return w to h
    } catch (e: Exception) {
        // 读不出来走默认值
    }
    return 1920 to 1080
}

private class BitReader(private val b: ByteArray) {
    private var pos = 0

    fun bits(n: Int): Int {
        var v = 0
        repeat(n) {
            val byte = b[pos shr 3].toInt() and 0xff
            v = (v shl 1) or ((byte shr (7 - (pos and 7))) and 1)
            pos++
        }
        return v
    }

    fun skip(n: Int) {
        pos += n
        if (pos > b.size * 8) throw IndexOutOfBoundsException()
    }

    fun ue(): Int {
        var zeros = 0
        while (bits(1) == 0) {
            zeros++
            if (zeros > 31) throw IllegalStateException()
        }
        return (1 shl zeros) - 1 + bits(zeros)
    }
}

/// MediaCodec 硬解，异步模式跑在自己的线程上；解出来的帧直接渲染到给它的 Surface（Flutter 纹理或平台视图）。
/// onBroken 的参数表示这个解码器一帧都没出就坏了：多半是它不认这种 Surface。
private class DeskDecoder(
    private val onImage: (width: Int, height: Int, ms: Double) -> Unit,
    private val onDecodedLTR: (frame: Long) -> Unit,
    private val onBroken: (unrendered: Boolean) -> Unit,
) {
    private val thread = HandlerThread("posse.desk.decode").apply { start() }
    private val handler = Handler(thread.looper)
    private var codec: MediaCodec? = null
    private var formatKey: List<ByteArray>? = null
    private var surface: Surface? = null
    private val pending = ArrayDeque<AccessUnit>()
    private val free = ArrayDeque<Int>()
    private val started = HashMap<Long, Double>()
    private val silentPts = HashSet<Long>()
    private val ltrPts = HashMap<Long, Long>()
    private var pts = 0L
    private var width = 0
    private var height = 0
    private var rendered = false

    /// 换了 Surface（App 回到前台后纹理重建）要重建解码器，等下一张关键帧带参数集来。
    fun setSurface(value: Surface?) {
        handler.post {
            surface = value
            release()
        }
    }

    /// 退后台释放硬解实例但保留 surface 引用（API>=29 SurfaceProducer 保留末帧）。
    fun pause() {
        handler.post {
            release()
        }
    }

    fun push(unit: AccessUnit) {
        handler.post {
            val sets = parameterSets(unit.nals)
            if (sets != null && (codec == null || !sameSets(sets, formatKey))) {
                release()
                formatKey = sets
                configure(sets)
            }
            if (codec == null) return@post
            // 解码跟不上时堆着的帧不能丢（后面的 P 帧要参考它们），只防止无限涨
            if (pending.size > 120) {
                release()
                onBroken(false)
                return@post
            }
            pending.addLast(unit)
            feed()
        }
    }

    fun shutdown() {
        val done = CountDownLatch(1)
        handler.post {
            release()
            done.countDown()
        }
        done.await()
        thread.quitSafely()
    }

    private fun configure(sets: List<ByteArray>) {
        val target = surface ?: return
        val (w, h) = spsSize(sets[1])
        val name = MediaCodecList(MediaCodecList.REGULAR_CODECS).findDecoderForFormat(
            MediaFormat.createVideoFormat(MediaFormat.MIMETYPE_VIDEO_HEVC, w, h),
        )
        // 先带低延迟的键试，个别解码器不认其中的键、配置失败时退回最朴素的设置。
        // 海思不认 KEY_LOW_LATENCY（configure 报 0x80001001），直接用朴素的
        val hisi = deskIsHisiDecoder(name)
        for (tuned in if (hisi) listOf(false) else listOf(true, false)) {
            val created = try {
                if (name != null) MediaCodec.createByCodecName(name) else MediaCodec.createDecoderByType(MediaFormat.MIMETYPE_VIDEO_HEVC)
            } catch (e: Exception) {
                return
            }
            created.setCallback(callback(), handler)
            try {
                created.configure(format(sets, w, h, if (tuned) name ?: "" else null), target, null, 0)
                created.start()
            } catch (e: Exception) {
                try {
                    created.release()
                } catch (_: Exception) {
                }
                continue
            }
            width = w
            height = h
            rendered = false
            codec = created
            return
        }
        onBroken(true)
    }

    /// tuned 是解码器名，为空时不加低延迟的键。
    private fun format(sets: List<ByteArray>, w: Int, h: Int, tuned: String?): MediaFormat {
        val format = MediaFormat.createVideoFormat(MediaFormat.MIMETYPE_VIDEO_HEVC, w, h)
        val csd = java.io.ByteArrayOutputStream()
        for (s in sets) {
            csd.write(byteArrayOf(0, 0, 0, 1))
            csd.write(s)
        }
        format.setByteBuffer("csd-0", java.nio.ByteBuffer.wrap(csd.toByteArray()))
        // 关键帧可能比按分辨率估的默认输入缓冲大
        format.setInteger(MediaFormat.KEY_MAX_INPUT_SIZE, maxOf(w * h, 1 shl 20))
        if (tuned == null) return format
        // 要的是延迟最低：低延迟模式、实时优先级，高通另有自己的低延迟开关（Moonlight 也这样设）。
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) format.setInteger(MediaFormat.KEY_LOW_LATENCY, 1)
        format.setInteger(MediaFormat.KEY_PRIORITY, 0)
        if (tuned.startsWith("c2.qti") || tuned.startsWith("OMX.qcom")) {
            format.setInteger("vendor.qti-ext-dec-low-latency.enable", 1)
            format.setInteger("vendor.qti-ext-dec-picture-order.enable", 1)
        }
        return format
    }

    private fun callback() = object : MediaCodec.Callback() {
        override fun onInputBufferAvailable(c: MediaCodec, index: Int) {
            if (c !== codec) return
            free.addLast(index)
            feed()
        }

        override fun onOutputBufferAvailable(c: MediaCodec, index: Int, info: MediaCodec.BufferInfo) {
            if (c !== codec) return
            val silent = silentPts.remove(info.presentationTimeUs)
            val ltrFrame = ltrPts.remove(info.presentationTimeUs)
            val start = started.remove(info.presentationTimeUs)
            val render = !silent && info.size > 0
            try {
                c.releaseOutputBuffer(index, render)
            } catch (e: IllegalStateException) {
                return
            }
            if (ltrFrame != null) {
                onDecodedLTR(ltrFrame)
            }
            if (render) {
                rendered = true
                val ms = if (start != null) (now() - start) * 1000 else 0.0
                onImage(width, height, ms)
            }
        }

        override fun onError(c: MediaCodec, e: MediaCodec.CodecException) {
            if (c !== codec) return
            val unrendered = !rendered
            release()
            onBroken(unrendered)
        }

        override fun onOutputFormatChanged(c: MediaCodec, f: MediaFormat) {
            if (c !== codec) return
            var fw = f.getInteger(MediaFormat.KEY_WIDTH)
            var fh = f.getInteger(MediaFormat.KEY_HEIGHT)
            if (f.containsKey("crop-right") && f.containsKey("crop-left")) {
                fw = f.getInteger("crop-right") - f.getInteger("crop-left") + 1
            }
            if (f.containsKey("crop-bottom") && f.containsKey("crop-top")) {
                fh = f.getInteger("crop-bottom") - f.getInteger("crop-top") + 1
            }
            width = fw
            height = fh
        }
    }

    private fun feed() {
        val c = codec ?: return
        while (pending.isNotEmpty() && free.isNotEmpty()) {
            val unit = pending.removeFirst()
            val index = free.removeFirst()
            val slices = unit.nals.filter { deskNalType(it) !in 32..35 }
            if (slices.isEmpty()) {
                free.addFirst(index)
                continue
            }
            try {
                val buf = c.getInputBuffer(index) ?: continue
                buf.clear()
                var size = 0
                for (nal in slices) {
                    buf.put(byteArrayOf(0, 0, 0, 1))
                    buf.put(nal)
                    size += 4 + nal.size
                }
                val t = pts++
                if (unit.ltr) {
                    ltrPts[t] = unit.frame
                    if (ltrPts.size > 128) ltrPts.keys.minOrNull()?.let { ltrPts.remove(it) }
                }
                if (unit.silent) {
                    silentPts.add(t)
                    if (silentPts.size > 128) silentPts.minOrNull()?.let { silentPts.remove(it) }
                } else {
                    started[t] = now()
                    if (started.size > 64) started.keys.minOrNull()?.let { started.remove(it) }
                }
                c.queueInputBuffer(index, 0, size, t, 0)
            } catch (e: Exception) {
                // 缓冲不够大或解码器已经坏了：重建，等关键帧
                release()
                onBroken(false)
                return
            }
        }
    }

    private fun release() {
        val c = codec ?: run {
            formatKey = null
            return
        }
        codec = null
        formatKey = null
        pending.clear()
        free.clear()
        started.clear()
        silentPts.clear()
        ltrPts.clear()
        try {
            c.stop()
        } catch (_: Exception) {
        }
        try {
            c.release()
        } catch (_: Exception) {
        }
    }

    private fun parameterSets(nals: List<ByteArray>): List<ByteArray>? {
        var vps: ByteArray? = null
        var sps: ByteArray? = null
        var pps: ByteArray? = null
        for (nal in nals) {
            when (deskNalType(nal)) {
                32 -> if (vps == null) vps = nal
                33 -> if (sps == null) sps = nal
                34 -> if (pps == null) pps = nal
            }
        }
        if (vps == null || sps == null || pps == null) return null
        return listOf(vps, sps, pps)
    }

    private fun sameSets(a: List<ByteArray>, b: List<ByteArray>?): Boolean =
        b != null && a.size == b.size && a.indices.all { a[it].contentEquals(b[it]) }
}

/// 判断硬解名称是否为海思解码器。
fun deskIsHisiDecoder(name: String?): Boolean =
    name != null && (name.startsWith("OMX.hisi") || name.startsWith("c2.hisi"))

/// 解 HEVC 用哪个解码器，没有时为空。
fun deskHevcDecoder(): String? =
    MediaCodecList(MediaCodecList.REGULAR_CODECS)
        .findDecoderForFormat(MediaFormat.createVideoFormat(MediaFormat.MIMETYPE_VIDEO_HEVC, 1920, 1080))

/// 机器能不能硬解 HEVC。不能时不去订阅，免得 Mac 白推流。
fun deskCanDecodeHevc(): Boolean =
    MediaCodecList(MediaCodecList.REGULAR_CODECS).codecInfos.any { info ->
        !info.isEncoder && info.supportedTypes.any { it.equals(MediaFormat.MIMETYPE_VIDEO_HEVC, true) }
    }

/// 专门的线程收 UDP。视频包在这里解密、拆 RTP、交给硬解，不经 Dart。
class DeskSession(
    toMobile: ByteArray,
    toMac: ByteArray,
    peers: List<InetSocketAddress>,
    private val tailscale: InetSocketAddress?,
    relay: InetSocketAddress?,
    relayToken: ByteArray?,
    nack: Boolean,
    startInView: Boolean,
) {
    /// 画面画在平台视图（SurfaceView）上，不画在 Flutter 纹理上：海思解码器在纹理的 Surface 上配不出输出缓冲区
    /// （视频播放也是这样，见 lib/files/video.dart）。开始时按解码器名定，纹理上一帧没出解码器就坏了也换过来，随下一次统计报给 Dart
    @Volatile var view = startInView
        private set

    @Volatile var onStats: ((Map<String, Any>) -> Unit)? = null
    @Volatile var onFrameDecoded: (() -> Unit)? = null

    private val keyToMobile = SecretKeySpec(toMobile, "AES")
    private val keyToMac = SecretKeySpec(toMac, "AES")
    private val openCipher = Cipher.getInstance("AES/GCM/NoPadding")
    private val sealCipher = Cipher.getInstance("AES/GCM/NoPadding")
    /// 直连候选（局域网等）和中转，hello 发给全部；收到 Mac 的包后只回给那条路。
    private val candidates: List<InetSocketAddress>
    private val relay: InetSocketAddress?
    private val relayToken: ByteArray
    private val ioLock = Object()
    private val statsLock = Object()
    private val flagLock = Object()
    /// Mac 最近一次发包来的地址，ioLock 保护
    private var active: InetSocketAddress? = null
    private var activeAt = 0.0
    private var socket: DatagramSocket? = null
    private var punchPeer: InetSocketAddress? = null
    private var punchUntil = 0.0
    private var sendN = 0L

    private val replay = DeskReplay()
    private val core: DeskReceiverCore
    private val decoderBroken = AtomicBoolean(false)
    private val decoder: DeskDecoder = DeskDecoder(::noteDecoded, ::noteDecodedLTR) { unrendered ->
        if (unrendered && !view) {
            view = true
            // 不再往纹理上配；等平台视图建好交来它的 Surface
            this.decoder.setSurface(null)
        }
        synchronized(statsLock) { decodeErrors++ }
        decoderBroken.set(true)
    }
    /// 输入从主线程来，安卓不让主线程收发网络（会抛 NetworkOnMainThreadException），按序交给这条线程发
    private val sender = java.util.concurrent.Executors.newSingleThreadExecutor()
    private var thread: Thread? = null
    private val joined = CountDownLatch(1)

    private var stopped = false
    private var paused = false
    private var needReset = false

    private var silentDecoded = 0
    private var confirmedLTRFrame = 0L
    private var decodeErrors = 0
    private var heardAt = 0.0
    private var gotVideo = false
    private var linkAlive = false
    private var hasStartedOnce = false
    private val videoRate = DeskRate()
    private val receivedAt = ArrayList<Double>()
    private val decodedAt = ArrayList<Double>()
    private val decodeMs = ArrayList<Pair<Double, Double>>()
    private var shownAt = 0.0
    private var shown = DeskShown()
    private var pictureWidth = 0
    private var pictureHeight = 0
    private var publicAddr: String? = null
    private var probes = 0

    init {
        require(toMobile.size == 32 && toMac.size == 32)
        val hasValidRelay = relay != null && relayToken != null && relayToken.size == DESK_RELAY_TOKEN_LEN
        require(peers.isNotEmpty() || tailscale != null || hasValidRelay)
        val all = ArrayList<InetSocketAddress>(peers)
        if (tailscale != null) all.add(tailscale)
        if (relay != null && relayToken != null && relayToken.size == DESK_RELAY_TOKEN_LEN) {
            this.relay = relay
            this.relayToken = relayToken
            all.add(relay)
        } else {
            this.relay = null
            this.relayToken = ByteArray(0)
        }
        candidates = all
        core = DeskReceiverCore(
            nack = nack,
            sendPacket = { kind, plain -> send(kind, plain) },
            deliverUnits = { units, _ -> flushUnits(units) },
            monoUsFn = ::monoUs,
            monoSecondsFn = ::now,
        )
        core.onFrameRollback = { frame ->
            synchronized(statsLock) {
                val rb = frame <= core.lastGoodFrame || frame <= confirmedLTRFrame
                if (rb) confirmedLTRFrame = 0L
                rb
            }
        }
    }

    /// 纹理的 Surface；画在平台视图上时不用它。
    fun setTextureSurface(surface: Surface?) {
        if (!view) changeSurface(surface)
    }

    /// 平台视图的 Surface。
    fun setViewSurface(surface: Surface?) {
        if (view) changeSurface(surface)
    }

    // 换了 Surface 解码器要重建，之前的关键帧可能已经被丢掉；画面静止时 Mac 不出帧，要主动要一张
    private fun changeSurface(surface: Surface?) {
        decoder.setSurface(surface)
        if (surface != null) decoderBroken.set(true)
    }

    /// 明文已经是 EncodeInput 的布局。和 hello 共用发送计数器，可以从任意线程调用。
    fun sendInput(plain: ByteArray) {
        try {
            sender.execute { send(DESK_KIND_INPUT, plain) }
        } catch (e: java.util.concurrent.RejectedExecutionException) {
            // 已经停了
        }
    }

    /// 向 Mac 出口的公网地址打洞：几秒内连发打洞包，同时把 hello、report 也发过去。
    fun punch(peer: InetSocketAddress) {
        synchronized(ioLock) {
            punchPeer = peer
            punchUntil = now() + 4
        }
    }

    fun start() {
        val t = Thread({ loop() }, "posse.desk")
        thread = t
        t.start()
    }

    fun requestStop() {
        synchronized(flagLock) {
            stopped = true
            flagLock.notifyAll()
        }
    }

    /// 建好了却没开始（停止抢在前面，代数变了）：收包线程没起来，它收尾时关的解码线程和发送线程在这里关。
    fun discard() {
        if (thread != null) return
        sender.shutdown()
        decoder.shutdown()
    }

    fun setPaused(value: Boolean) {
        synchronized(flagLock) {
            if (value) {
                paused = true
            } else if (paused) {
                paused = false
                needReset = true
                flagLock.notifyAll()
            }
        }
    }

    private fun waitWhilePaused() {
        synchronized(flagLock) {
            while (paused && !stopped) {
                try {
                    flagLock.wait()
                } catch (_: InterruptedException) {
                    return
                }
            }
        }
    }

    fun waitUntilStopped() {
        if (thread == null) return
        joined.await()
    }

    private fun takeFlags(): Triple<Boolean, Boolean, Boolean> = synchronized(flagLock) {
        val reset = needReset
        needReset = false
        Triple(stopped, paused, reset)
    }

    /// 重新 hello。同密钥恢复时保留 replay 窗口（Mac 侧 sendN 单调递增不归零）；仅首次启动清空。
    private fun prepareForPeer(resetReplay: Boolean) {
        synchronized(ioLock) {
            active = null
            punchPeer = null
            punchUntil = 0.0
        }
        publicAddr = null
        probes = 0
        gotVideo = false
        linkAlive = false
        if (resetReplay) {
            replay.reset()
        }
        core.reset()
        silentDecoded = 0
        synchronized(statsLock) {
            confirmedLTRFrame = 0L
            decodeErrors = 0
            videoRate.reset()
            receivedAt.clear()
            decodedAt.clear()
            decodeMs.clear()
            shownAt = 0.0
            shown = DeskShown()
        }
    }

    private fun loop() {
        var sock: DatagramSocket? = null
        try {
            var nextHello = 0.0
            var nextRegister = 0.0
            var nextReport = 0.0
            var nextKey = 0.0
            var nextStats = 0.0
            var nextProbe = 0.0
            var nextPunch = 0.0
            val buf = ByteArray(2048)
            val packet = DatagramPacket(buf, buf.size)
            while (true) {
                val (stop, pause, reset) = takeFlags()
                if (stop) break
                if (pause) {
                    if (sock != null) {
                        closeSocket()
                        sock = null
                    }
                    decoder.pause()
                    linkAlive = false
                    gotVideo = false
                    waitWhilePaused()
                    continue
                }
                if (sock == null || reset) {
                    if (sock != null) closeSocket()
                    sock = openSocket()
                    if (sock == null) {
                        Thread.sleep(200)
                        continue
                    }
                    synchronized(ioLock) { socket = sock }
                    prepareForPeer(resetReplay = !hasStartedOnce)
                    hasStartedOnce = true
                    val t = now()
                    nextHello = t
                    nextRegister = t
                    nextReport = t
                    nextKey = t
                    nextStats = t
                }
                if (decoderBroken.getAndSet(false)) {
                    core.markDecoderBroken()
                }
                val t = now()
                if (syncConfirmedLTRFrame()) {
                    sendReport()
                    nextReport = t + 0.1
                }
                if (relay != null && t >= nextRegister) {
                    registerRelay()
                    nextRegister = t + 5
                }
                // 画面经中转到了才探测：局域网通着不用打洞。探测几次没回就算了
                if (relay != null && publicAddr == null && probes < 6 && t >= nextProbe && gotVideo && path() == "relay") {
                    sendControl(deskRelayProbe(), relay)
                    probes++
                    nextProbe = t + 0.5
                }
                if (t >= nextPunch) {
                    punchTarget(t)?.let {
                        sendControl(deskRelayPunch(), it)
                        nextPunch = t + 0.05
                    }
                }
                if (!gotVideo && t >= nextHello) {
                    send(DESK_KIND_HELLO, ByteArray(0))
                    nextHello = t + 0.1
                }
                if (t >= nextReport) {
                    sendReport()
                    nextReport = t + 0.1
                }
                // 进来时多半赶不上开头那个关键帧，参数集还没有，先要一张。丢包之后也走这里。
                if (core.waitingKey && (t >= nextKey || core.nextKeyNow)) {
                    core.nextKeyNow = false
                    send(DESK_KIND_KEYFRAME, ByteArray(0))
                    nextKey = t + 0.2
                }
                if (t >= nextStats) {
                    emitStats(t)
                    nextStats = t + 0.2
                }
                core.serviceMissing(t)
                packet.setData(buf, 0, buf.size)
                try {
                    sock.receive(packet)
                } catch (e: SocketTimeoutException) {
                    continue
                } catch (e: Exception) {
                    // 换网络时 socket 可能报错，重开一个
                    closeSocket()
                    sock = null
                    continue
                }
                val n = packet.length
                val from = packet.socketAddress as? InetSocketAddress ?: continue
                // 中转的回执、探测回包和 Mac 的打洞包都不是 desk 包
                if (deskIsRelayControl(buf, n)) {
                    if (relay != null && sameAddr(from, relay)) {
                        deskParseRelayProbeReply(buf, n)?.let {
                            publicAddr = it
                            emitStats(now())
                        }
                    }
                    continue
                }
                val opened = deskOpenPacket(openCipher, keyToMobile, DESK_DIR_TO_MOBILE, buf, n) ?: continue
                if (!replay.accept(opened.second)) continue
                val rxNow = now()
                val becameAlive = !linkAlive
                linkAlive = true
                heardAt = rxNow
                noteActive(from)
                if (opened.first == DESK_KIND_BEAT) {
                    core.noteBeat(opened.third)
                    emitStats(rxNow)
                    continue
                }
                if (becameAlive) {
                    emitStats(rxNow)
                }
                if (opened.first == DESK_KIND_TAIL) {
                    core.noteTail(opened.third, now())
                    continue
                }
                if (opened.first == DESK_KIND_PARITY) {
                    core.noteParity(opened.third, now())
                    continue
                }
                if (opened.first != DESK_KIND_VIDEO) continue
                gotVideo = true
                if (opened.third.size < 29) continue
                core.receive(opened.third, now())
            }
        } catch (e: InterruptedException) {
            // 停下
        } finally {
            sender.shutdown()
            decoder.shutdown()
            closeSocket()
            joined.countDown()
        }
    }

    /// 同一次收包/drain 拼出多帧时，前 count-1 帧静默推进参考链、仅最后一帧渲染上屏。
    private fun flushUnits(ready: List<AccessUnit>) {
        if (ready.isEmpty()) return
        val t = now()
        val lastIndex = ready.size - 1
        for (i in 0 until ready.size) {
            val unit = ready[i]
            if (i < lastIndex) {
                unit.silent = true
                silentDecoded++
            }
            noteVideo(unit, t)
            decoder.push(unit)
        }
    }

    private fun sendReport() {
        core.buildAndSendReport { syncConfirmedLTRFrame() }
    }

    private fun send(kind: Int, plain: ByteArray) {
        synchronized(ioLock) {
            val sock = socket ?: return
            sendN++
            val packet = deskSealPacket(sealCipher, keyToMac, DESK_DIR_TO_MAC, kind, sendN, plain) ?: return
            // 2 秒没收到 Mac 的包就当路断了，重新发给全部候选，Mac 从哪条收到就从哪条回
            val t = now()
            val current = active
            if (current != null && t - activeAt < 2) {
                sendRaw(sock, packet, current)
            } else {
                for (dest in candidates) sendRaw(sock, packet, dest)
            }
            val peer = punchPeer
            if (peer != null && t < punchUntil && (current == null || !sameAddr(current, peer))) {
                sendRaw(sock, packet, peer)
            }
        }
    }

    private fun punchTarget(t: Double): InetSocketAddress? = synchronized(ioLock) {
        val peer = punchPeer
        if (peer != null && t < punchUntil) peer else null
    }

    /// 画面现在走哪条路：lan（局域网等直连地址）、tailscale（内置 Tailscale 回环桥）、relay、punched（打洞直连），还没收到为空。
    private fun path(): String? = synchronized(ioLock) {
        val current = active ?: return null
        if (now() - activeAt >= 2) return null
        if (relay != null && sameAddr(current, relay)) return "relay"
        if (tailscale != null && sameAddr(current, tailscale)) return "tailscale"
        val peer = punchPeer
        if (peer != null && sameAddr(current, peer)) return "punched"
        "lan"
    }

    /// 不加密的控制包（探测、打洞）。
    private fun sendControl(packet: ByteArray, dest: InetSocketAddress) {
        synchronized(ioLock) {
            val sock = socket ?: return
            sendRaw(sock, packet, dest)
        }
    }

    /// 调用方持有 ioLock。
    private fun sendRaw(sock: DatagramSocket, packet: ByteArray, dest: InetSocketAddress) {
        try {
            sock.send(DatagramPacket(packet, packet.size, dest))
        } catch (e: Exception) {
            // 没网、地址不可达：下一轮再发
        }
    }

    /// 向中转登记：明文，'HRY1'、身份 2、16 字节令牌。兼当保活，换网络后中转靠它更新地址。
    private fun registerRelay() {
        val dest = relay ?: return
        sendControl(deskRelayRegister(relayToken), dest)
    }

    private fun noteActive(from: InetSocketAddress) {
        synchronized(ioLock) {
            val punched = punchPeer?.let { sameAddr(it, from) } ?: false
            if (!punched && candidates.none { sameAddr(it, from) }) return
            active = from
            activeAt = now()
        }
    }

    private fun closeSocket() {
        val sock = synchronized(ioLock) {
            val s = socket
            socket = null
            s
        }
        sock?.close()
    }

    /// 码率只算视频本身：RTP 头、加密开销、重复的补发都不算，和 Moonlight 一样按帧的长度记。
    private fun noteVideo(unit: AccessUnit, t: Double) {
        val bytes = unit.nals.sumOf { it.size }
        synchronized(statsLock) {
            videoRate.add(bytes, t)
            receivedAt.add(t)
            receivedAt.removeAll { t - it > 2 }
        }
    }

    private fun noteDecodedLTR(frame: Long) {
        synchronized(statsLock) {
            if (frame > confirmedLTRFrame) confirmedLTRFrame = frame
        }
    }

    private fun syncConfirmedLTRFrame(): Boolean {
        val confirmed = synchronized(statsLock) { confirmedLTRFrame }
        if (confirmed > core.lastGoodFrame) {
            val first = core.lastGoodFrame == 0L
            core.lastGoodFrame = confirmed
            return first
        }
        return false
    }

    private fun noteDecoded(width: Int, height: Int, ms: Double) {
        val t = now()
        synchronized(statsLock) {
            if (shownAt == 0.0) shownAt = t
            decodedAt.add(t)
            decodeMs.add(t to ms)
            decodedAt.removeAll { t - it > 2 }
            decodeMs.removeAll { t - it.first > 2 }
            pictureWidth = width
            pictureHeight = height
        }
        onFrameDecoded?.invoke()
    }

    private fun emitStats(t: Double) {
        val show: DeskShown
        val width: Int
        val height: Int
        val errs: Int
        synchronized(statsLock) {
            if (shownAt > 0 && t - shownAt >= 1) {
                shownAt = t
                val samples = decodeMs.filter { t - it.first <= 1 }.map { it.second }.sorted()
                val last = decodedAt.lastOrNull()
                shown = DeskShown(
                    fps = decodedAt.count { t - it <= 1 }.toDouble(),
                    received = receivedAt.count { t - it <= 1 }.toDouble(),
                    bitrate = videoRate.average(t),
                    peak = videoRate.peak(t),
                    // Mac 只在画面变了时出帧，1 秒没新帧是画面没动，不是卡了。前提是 Mac 的包（至少每秒一次的 beat）
                    // 还在来、也不在等关键帧：断网或丢包等关键帧时画面也不动，那是卡住
                    still = (last != null && t - last > 1) && !core.waitingKey && t - heardAt < 2.5,
                    decodeMs = if (samples.isEmpty()) 0.0 else samples[samples.size / 2],
                )
            }
            show = shown
            width = pictureWidth
            height = pictureHeight
            errs = decodeErrors
        }
        val stats = HashMap<String, Any>()
        stats["fps"] = show.fps
        stats["received"] = show.received
        stats["bitrate"] = show.bitrate
        stats["peak"] = show.peak
        stats["still"] = show.still
        stats["loss"] = core.lossTotal
        stats["decodeMs"] = show.decodeMs
        stats["decodeErrors"] = errs
        stats["recoveries"] = core.recoveries
        stats["ltrRecoveries"] = core.ltrRecoveries
        stats["parityRecovered"] = core.parityRecovered
        stats["silentDecoded"] = silentDecoded
        stats["rttMs"] = core.rtt * 1000.0
        stats["hasMeasuredRtt"] = core.hasMeasuredRtt
        stats["width"] = width
        stats["height"] = height
        stats["video"] = gotVideo
        stats["linkAlive"] = linkAlive
        stats["ack"] = core.inputAck
        stats["view"] = view
        publicAddr?.let { stats["public"] = it }
        path()?.let { stats["path"] = it }
        onStats?.invoke(stats)
    }

    private fun openSocket(): DatagramSocket? = try {
        DatagramSocket(null).apply {
            bind(InetSocketAddress(0))
            // 没包来时也要醒得勤一点：3 ms 唤醒粒度确保奇偶宽限到期、备份 NACK 与紧凑重试按时触发
            soTimeout = 3
            // 默认接收缓冲很小，关键帧连续十几个包会在套接字里被丢掉。
            receiveBufferSize = 1 shl 20
        }
    } catch (e: Exception) {
        null
    }
}
