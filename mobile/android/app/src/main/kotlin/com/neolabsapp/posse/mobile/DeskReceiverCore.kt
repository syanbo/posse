package com.neolabsapp.posse.mobile

/// 远程桌面视频接收、重排、奇偶 0-RTT 还原、NACK、跳帧恢复与报告生成纯逻辑状态机。
/// 零 socket / MediaCodec / Android Framework 依赖，供 DeskSession 与 JVM 回放单测共用。
internal class DeskReceiverCore(
    private val nack: Boolean,
    private val sendPacket: (kind: Int, plain: ByteArray) -> Unit,
    private val deliverUnits: (units: List<AccessUnit>, arrival: Double) -> Unit,
    private val monoUsFn: () -> Long,
    private val monoSecondsFn: () -> Double,
) {
    private val depacketizer = HevcDepacketizer()
    private val held = HashMap<Int, Pair<ByteArray, Double>>()
    private val missing = HashMap<Int, DeskMiss>()
    private val parityCacheSeq = IntArray(DESK_PARITY_CACHE_SIZE) { -1 }
    private val parityCacheData = arrayOfNulls<ByteArray>(DESK_PARITY_CACHE_SIZE)
    private val parityBlocks = ArrayList<DeskParityBlock>()
    private val gapsUs = ArrayList<Long>()
    private val delays = ArrayList<Double>()
    private val delayFloor = ArrayList<Pair<Long, Double>>()

    var expect = 0
        private set
    var haveSeq = false
        private set
    var highest = 0
        private set
    var rtt = 0.15
        private set
    var hasMeasuredRtt = false
        private set
    var lastEchoedMonoUs = 0L
        private set
    var parityRecovered = 0
        private set
    var ltrRecoveries = 0
        private set
    var recoveries = 0
        private set
    var parityActive = false
        private set
    var lastGoodFrame = 0L
    var needIDR = false
    var waitingKey = true
        private set
    var nextKeyNow = false
    var primed = false
        private set
    var lossInterval = 0L
        private set
    var lossTotal = 0L
        private set
    var packetsInterval = 0L
        private set
    var inputAck = 0L
        private set

    private var lastRefreshAsk = 0.0
    private var fillFrame: Long? = null
    private var lastFrameAt = 0.0

    fun reset() {
        depacketizer.reset()
        waitingKey = true
        nextKeyNow = false
        primed = false
        haveSeq = false
        expect = 0
        highest = 0
        held.clear()
        missing.clear()
        rtt = 0.15
        hasMeasuredRtt = false
        lastEchoedMonoUs = 0L
        parityRecovered = 0
        ltrRecoveries = 0
        recoveries = 0
        parityActive = false
        parityCacheSeq.fill(-1)
        parityCacheData.fill(null)
        parityBlocks.clear()
        lastGoodFrame = 0L
        needIDR = false
        lastRefreshAsk = 0.0
        fillFrame = null
        lastFrameAt = 0.0
        lossInterval = 0L
        lossTotal = 0L
        packetsInterval = 0L
        gapsUs.clear()
        delays.clear()
        delayFloor.clear()
    }

    fun markDecoderBroken() {
        needIDR = true
        markLost()
    }

    fun markLost() {
        if (!waitingKey) {
            waitingKey = true
            // 下一圈马上要关键帧，不等上一个 200 ms 间隔走完。
            nextKeyNow = true
        }
    }

    private fun cacheVideo(seq: Int, plain: ByteArray) {
        val idx = seq and 0x1ff
        parityCacheSeq[idx] = seq
        parityCacheData[idx] = plain
    }

    private fun cachedVideo(seq: Int): ByteArray? {
        val idx = seq and 0x1ff
        return if (parityCacheSeq[idx] == seq) parityCacheData[idx] else null
    }

    private fun recordLoss(n: Long) {
        if (n <= 0) return
        lossInterval += n
        lossTotal += n
    }

    private fun countUncountedMissing(): Long {
        var n = 0L
        for (m in missing.values) {
            if (m.asked == 0) n++
        }
        return n
    }

    /// 一个视频包按 RTP 序号排进来。正好是下一个就交给拆包，再把排在后面已经到了的接着交；
    /// 跳过了几个先记入 missing：仅在真正发 NACK、奇偶还原、跳帧/放弃或 !nack 时计入丢包，避免 UDP 轻度乱序误记丢包。
    /// 注：重传包与重复到达包仍按既有口径计入 packetsInterval。
    fun receive(plain: ByteArray, arrival: Double, fromParity: Boolean = false) {
        if (plain.size < 29) return
        val seq = deskBeU16(plain, 19)
        if (!fromParity) {
            packetsInterval++
        }
        if (!haveSeq) {
            expect = seq
            highest = seq
            haveSeq = true
        }
        val ahead = (seq - expect) and 0xffff
        // 回绕过来的旧包、重复的补发
        if (ahead >= 32768) return
        cacheVideo(seq, plain)
        var filled = fromParity
        val miss = missing.remove(seq)
        if (miss != null) {
            filled = true
            if (fromParity && miss.asked == 0) {
                // 奇偶 0-RTT 还原在首轮 NACK 之前救回，补记真实丢包 1 次
                recordLoss(1)
            }
            if (!fromParity && !hasMeasuredRtt && miss.asked > 0) {
                // 仅在连旧 Mac 尚未收到单调时钟回显时兜底估算 RTT
                rtt = rtt * 0.8 + maxOf(arrival - miss.firstAsk, 0.005) * 0.2
            }
        } else if (ahead > 0 && held.containsKey(seq)) {
            return
        }
        var addedMissing = false
        var immediateNack = false
        var burstMiss = false
        // highest 比 expect 还小一个（前面的都交了）时 far 是 -1
        val far = ((highest - expect) and 0xffff).toShort().toInt()
        if (fromParity && miss == null && ahead > far) {
            // 块尾包丢失且奇偶包先于后续包/Tail 到达，missing 尚未建表，显式补记 1 次丢包
            recordLoss(1)
        }
        if (ahead > far) {
            val gap = ahead - far - 1
            if (nack && gap > 0 && gap <= DESK_NACK_WINDOW) {
                // 单包缺口给予微宽限（奇偶激活 2ms / 纯乱序 3ms），规避 5G/Wi-Fi 轻度乱序误发 NACK 与误记丢包
                val useGrace = gap == 1
                val grace = when {
                    !useGrace -> 0.0
                    parityActive -> arrival + DESK_PARITY_GRACE
                    else -> arrival + DESK_REORDER_GRACE
                }
                var s = (highest + 1) and 0xffff
                while (s != seq) {
                    if (!missing.containsKey(s) && !held.containsKey(s)) {
                        missing[s] = DeskMiss(arrival, grace)
                        addedMissing = true
                    }
                    s = (s + 1) and 0xffff
                }
                if (!useGrace) immediateNack = true
                if (gap >= 3) burstMiss = true
            } else if (gap > 0) {
                // 不能补（!nack），或者一下断了太多（gap > NACK_WINDOW）：结清未计账的缺口与本次断档
                recordLoss(countUncountedMissing() + gap.toLong())
                held.clear()
                missing.clear()
                depacketizer.clearFrame()
                expect = seq
                highest = seq
                markLost()
                val ready = ArrayList<AccessUnit>()
                collectUnit(plain, arrival, false, ready)
                if (ready.isNotEmpty()) deliverUnits(ready, arrival)
                return
            }
            highest = seq
        }
        if (seq == expect) {
            val ready = ArrayList<AccessUnit>()
            collectUnit(plain, arrival, filled, ready)
            drain(ready)
            if (ready.isNotEmpty()) deliverUnits(ready, arrival)
        } else {
            held[seq] = plain to arrival
        }
        if (addedMissing && missing.isNotEmpty()) {
            val nearMissing = missing.keys.filter { ((it - expect) and 0xffff) < 12 }
            if (nearMissing.size >= 2) {
                for (s in nearMissing) missing[s]?.graceUntil = 0.0
                immediateNack = true
            }
            if (burstMiss) {
                maybeRequestRefresh(arrival)
            }
        }
        if (!fromParity && parityBlocks.isNotEmpty()) {
            tryResolveParity(arrival)
        }
        val recoveryPkt = (plain[0].toInt() and 0x05) != 0
        if (immediateNack || (recoveryPkt && missing.containsKey(expect))) {
            serviceMissing(arrival)
        }
    }

    /// 接收块级 XOR 奇偶冗余包并尝试 0-RTT 还原块内单包缺失。
    fun noteParity(plain: ByteArray, t: Double) {
        val block = deskParseParityBlock(plain) ?: return
        parityActive = true
        parityBlocks.add(block)
        while (parityBlocks.size > DESK_PARITY_BLOCK_CAP) {
            parityBlocks.removeAt(0)
        }
        tryResolveParity(t)
        if (parityBlocks.any { it.baseSeq == block.baseSeq && it.count == block.count }) {
            var cleared = false
            var missingInBlock = 0
            for (i in 0 until block.count) {
                val s = (block.baseSeq + i) and 0xffff
                val m = missing[s]
                if (m != null) {
                    missingInBlock++
                    if (m.graceUntil > 0.0) {
                        m.graceUntil = 0.0
                        cleared = true
                    }
                }
            }
            if (missingInBlock >= 3) {
                maybeRequestRefresh(t)
            }
            if (cleared || missingInBlock >= 2) {
                serviceMissing(t)
            }
        }
    }

    private fun tryResolveParity(arrival: Double) {
        if (!haveSeq || parityBlocks.isEmpty()) return
        var progress = true
        while (progress) {
            progress = false
            val kept = ArrayList<DeskParityBlock>(parityBlocks.size)
            val recovered = ArrayList<ByteArray>()
            for (block in parityBlocks) {
                val lastSeq = (block.baseSeq + block.count - 1) and 0xffff
                if (((lastSeq - expect) and 0xffff) >= 32768) continue
                var missSeq = 0
                var missCount = 0
                for (i in 0 until block.count) {
                    val s = (block.baseSeq + i) and 0xffff
                    if (cachedVideo(s) == null) {
                        missSeq = s
                        missCount++
                    }
                }
                if (missCount == 0) continue
                if (missCount > 1) {
                    kept.add(block)
                    continue
                }
                if (((missSeq - expect) and 0xffff) >= 32768) continue
                var lenXor = block.lenXor
                for (i in 0 until block.count) {
                    val s = (block.baseSeq + i) and 0xffff
                    if (s == missSeq) continue
                    cachedVideo(s)?.let { lenXor = lenXor xor it.size }
                }
                val recLen = lenXor and 0xffff
                if (recLen < 29 || recLen > block.bodyXor.size) continue
                val bytes = block.bodyXor.copyOf(recLen)
                for (i in 0 until block.count) {
                    val s = (block.baseSeq + i) and 0xffff
                    if (s == missSeq) continue
                    val p = cachedVideo(s) ?: continue
                    val n = minOf(p.size, recLen)
                    for (j in 0 until n) {
                        bytes[j] = (bytes[j].toInt() xor p[j].toInt()).toByte()
                    }
                }
                if (deskBeU16(bytes, 19) != missSeq) continue
                recovered.add(bytes)
            }
            parityBlocks.clear()
            parityBlocks.addAll(kept)
            for (recPlain in recovered) {
                parityRecovered++
                progress = true
                receive(recPlain, arrival, fromParity = true)
            }
        }
    }

    /// 帧尾序号探测：Mac 发完帧尾后 4ms 无新帧时发来 lastSeq，用于在下一帧到达前尽早察觉尾包丢失。
    fun noteTail(plain: ByteArray, t: Double) {
        if (plain.size < 2 || !haveSeq) return
        val lastSeq = deskBeU16(plain, 0)
        val ahead = (lastSeq - expect) and 0xffff
        if (ahead >= 32768) return
        val far = ((highest - expect) and 0xffff).toShort().toInt()
        val gap = ahead - far
        if (gap <= 0) return
        if (nack && gap <= DESK_NACK_WINDOW) {
            var s = (highest + 1) and 0xffff
            repeat(gap) {
                if (!missing.containsKey(s) && !held.containsKey(s)) {
                    missing[s] = DeskMiss(t, 0.0)
                }
                s = (s + 1) and 0xffff
            }
            highest = lastSeq
            if (gap >= 3) {
                maybeRequestRefresh(t)
            }
            // 由 serviceMissing 在首轮 NACK 时统一记账，避免与 noteTail 重复累加
            serviceMissing(t)
        } else {
            recordLoss(countUncountedMissing() + gap.toLong())
            held.clear()
            missing.clear()
            depacketizer.clearFrame()
            expect = (lastSeq + 1) and 0xffff
            highest = lastSeq
            markLost()
        }
    }

    private fun drain(ready: ArrayList<AccessUnit>) {
        while (true) {
            val (plain, at) = held.remove(expect) ?: return
            collectUnit(plain, at, false, ready)
        }
    }

    private fun maybeRequestRefresh(t: Double) {
        if (!primed || t - lastRefreshAsk < DESK_REFRESH_GAP) return
        lastRefreshAsk = t
        val rttMs = Math.round(rtt * 1000.0).toInt()
        sendPacket(DESK_KIND_KEYFRAME, deskEncodeRefreshKeyframe(rttMs))
    }

    /// 在 held 中查找一整帧完整收齐的恢复帧（key || flagRecovery），从首包到 RTP Marker 尾包序号连续齐全。
    private fun findCompleteRecoveryInHeld(): Pair<Int, Boolean>? {
        if (held.isEmpty()) return null
        val ordered = held.keys.sortedBy { (it - expect) and 0xffff }
        val seenFrames = HashSet<Long>()
        var best: Pair<Int, Boolean>? = null
        for (seq in ordered) {
            val plain = held[seq]?.first ?: continue
            val frameNum = deskBeU64(plain, 1)
            if (!seenFrames.add(frameNum)) continue
            val isKey = (plain[0].toInt() and 0x01) != 0
            val isRecovery = (plain[0].toInt() and 0x04) != 0
            if (!isKey && !(primed && !needIDR && isRecovery)) continue
            if ((plain[0].toInt() and 0x08) == 0) {
                val prev = cachedVideo((seq - 1) and 0xffff)
                if (prev != null) {
                    if (deskBeU64(prev, 1) == frameNum) continue
                } else if (plain.size >= 32) {
                    val fuType = (plain[29].toInt() shr 1) and 0x3f
                    if (fuType == 49 && (plain[31].toInt() and 0x80) == 0) continue
                }
            }
            var cur = seq
            var complete = false
            while (true) {
                val p = held[cur]?.first ?: break
                if (deskBeU64(p, 1) != frameNum) break
                if ((p[18].toInt() and 0x80) != 0) {
                    complete = true
                    break
                }
                cur = (cur + 1) and 0xffff
            }
            if (complete) {
                best = seq to (isRecovery && !isKey)
            }
        }
        return best
    }

    private fun skipToRecovery(recoveryStartSeq: Int, isLTR: Boolean, t: Double) {
        var s = expect
        while (s != recoveryStartSeq) {
            missing.remove(s)?.let { if (it.asked == 0) recordLoss(1) }
            held.remove(s)
            s = (s + 1) and 0xffff
        }
        depacketizer.clearFrame()
        expect = recoveryStartSeq
        if (!waitingKey) {
            if (isLTR) ltrRecoveries++ else recoveries++
        }
        val ready = ArrayList<AccessUnit>()
        drain(ready)
        if (ready.isNotEmpty()) deliverUnits(ready, t)
    }

    /// 点名要缺的包：新缺的马上要（带微宽限的到期再要），3ms 后跟发 1 次轻量备份 NACK 抵御上行单包丢包，
    /// 后续按紧凑重试间隔跨 RTT 再要，最多四次。最前缺包达短预算且 held 已有完整恢复帧时直接无花屏跳帧。
    fun serviceMissing(t: Double) {
        if (!nack || missing.isEmpty()) return
        val retry = minOf(maxOf(rtt * 1.15 + 0.005, 0.012), 0.25)
        val ask = ArrayList<Int>()
        for ((seq, miss) in missing) {
            if (miss.asked < 4) {
                val ready = when (miss.asked) {
                    0 -> t >= miss.graceUntil
                    1 -> t - miss.lastAsk >= DESK_BACKUP_NACK_DELAY
                    else -> t - miss.lastAsk >= retry
                }
                if (ready) {
                    ask.add(seq)
                    miss.lastAsk = t
                    if (miss.asked == 0) {
                        miss.firstAsk = t
                        recordLoss(1)
                    }
                    miss.asked++
                }
            }
        }
        if (ask.size > 1) {
            ask.sortBy { (it - expect) and 0xffff }
        }
        var start = 0
        while (start < ask.size) {
            val end = minOf(start + DESK_NACK_MAX, ask.size)
            sendPacket(DESK_KIND_NACK, deskEncodeNack(ask, start, end))
            start = end
        }
        val first = missing[expect] ?: return
        val preAsk = maxOf(rtt * 1.15, 0.025)
        if (t - first.found >= preAsk) {
            maybeRequestRefresh(t)
        }
        val shortGiveUp = minOf(maxOf(rtt * 1.6, 0.042), 0.12)
        val ltrSkipWait = minOf(maxOf(rtt * 0.75, 0.015), shortGiveUp)
        val wait = t - first.found
        val rec = findCompleteRecoveryInHeld()
        if (rec != null) {
            val canSkip = if (rec.second) wait >= ltrSkipWait else wait >= shortGiveUp
            if (canSkip) {
                skipToRecovery(rec.first, rec.second, t)
                return
            }
        }
        val giveUp = minOf(maxOf(rtt * 3 + 0.1, 0.25), 1.0)
        if (!(t - first.found > giveUp || held.size > 2048)) return
        val resume = held.keys.minByOrNull { (it - expect) and 0xffff }
        if (resume == null) {
            recordLoss(countUncountedMissing())
            missing.clear()
            expect = (highest + 1) and 0xffff
            markLost()
            return
        }
        var s = expect
        while (s != resume) {
            missing.remove(s)?.let { if (it.asked == 0) recordLoss(1) }
            s = (s + 1) and 0xffff
        }
        depacketizer.clearFrame()
        expect = resume
        markLost()
        val ready = ArrayList<AccessUnit>()
        drain(ready)
        if (ready.isNotEmpty()) deliverUnits(ready, t)
    }

    /// 帧号回滚回调：解码侧收到新 IDR 回滚帧号时同步清零 confirmedLTRFrame。
    var onFrameRollback: ((frame: Long) -> Boolean)? = null

    private fun collectUnit(plain: ByteArray, arrival: Double, filled: Boolean, ready: ArrayList<AccessUnit>) {
        expect = if (plain.size >= 21) (deskBeU16(plain, 19) + 1) and 0xffff else (expect + 1) and 0xffff
        val number = deskBeU64(plain, 1)
        if (filled) fillFrame = number
        val unit = depacketizer.push(plain) ?: return
        val idr = unit.nals.any { deskNalType(it) in 16..21 }
        if (waitingKey) {
            if (unit.key || idr || (primed && !needIDR && unit.recovery)) {
                if (primed) {
                    if (unit.recovery && !unit.key && !idr) ltrRecoveries++ else recoveries++
                }
                if (unit.key || idr) needIDR = false
                waitingKey = false
                primed = true
            } else {
                return
            }
        } else if (unit.key || idr) {
            needIDR = false
        }
        if (unit.key || idr) {
            val rolledBack = onFrameRollback?.invoke(unit.frame) ?: (unit.frame <= lastGoodFrame)
            if (rolledBack) lastGoodFrame = 0L
        }
        if (fillFrame == unit.frame) {
            lastFrameAt = 0.0
        } else {
            if (lastFrameAt != 0.0) {
                gapsUs.add(minOf(maxOf(arrival - lastFrameAt, 0.0) * 1_000_000, 4294967295.0).toLong())
            }
            lastFrameAt = maxOf(arrival, lastFrameAt)
            noteDelay(deskBeU64(plain, 9))
        }
        ready.add(unit)
    }

    fun buildAndSendReport(syncAckFrame: () -> Unit = {}) {
        val loss = lossInterval
        val packets = packetsInterval
        val high = expect.toLong()
        val gap = medianGap()
        val queue = queueDelayUs()
        lossInterval = 0
        packetsInterval = 0
        gapsUs.clear()
        delays.clear()
        syncAckFrame()
        val raw = deskEncodeReport(
            highest = high,
            loss = loss,
            packets = packets,
            queueUs = queue,
            gapUs = gap,
            monoUs = monoUsFn(),
            ackFrame = lastGoodFrame,
        )
        sendPacket(DESK_KIND_REPORT, raw)
    }

    /// 单调时钟与 Mac 采集时刻做差，常数钟差在 median - floor 时自动抵消；手机 NTP 校时不再污染延迟基线。
    private fun noteDelay(capture: Long) {
        if (capture <= 0) return
        val mono = monoSecondsFn()
        val delay = mono - capture / 1e9
        delays.add(delay)
        val second = kotlin.math.floor(mono).toLong()
        val last = delayFloor.lastOrNull()
        if (last != null && last.first == second) {
            delayFloor[delayFloor.size - 1] = second to minOf(last.second, delay)
        } else {
            delayFloor.add(second to delay)
        }
        delayFloor.removeAll { it.first < second - 10 }
    }

    private fun queueDelayUs(): Long? {
        if (delays.isEmpty()) return null
        val floor = delayFloor.minOfOrNull { it.second } ?: return null
        val sorted = delays.sorted()
        val queue = maxOf(0.0, sorted[sorted.size / 2] - floor)
        return minOf(queue * 1_000_000, 4294967295.0).toLong()
    }

    fun noteBeat(plain: ByteArray) {
        val beat = deskDecodeBeat(plain) ?: return
        inputAck = beat.inputAck
        val echoMonoUs = beat.echoMonoUs
        val holdUs = beat.holdUs
        if (echoMonoUs != null && holdUs != null) {
            val nowMonoUs = monoUsFn()
            if (echoMonoUs > lastEchoedMonoUs && echoMonoUs <= Long.MAX_VALUE - holdUs && nowMonoUs > echoMonoUs + holdUs) {
                lastEchoedMonoUs = echoMonoUs
                val sample = minOf(maxOf((nowMonoUs - echoMonoUs - holdUs) / 1_000_000.0, 0.002), 10.0)
                if (!hasMeasuredRtt) {
                    rtt = sample
                    hasMeasuredRtt = true
                } else {
                    rtt = rtt * 0.75 + sample * 0.25
                }
            }
        }
    }

    private fun medianGap(): Long {
        if (gapsUs.isEmpty()) return 0
        val sorted = gapsUs.sorted()
        return sorted[sorted.size / 2]
    }
}
