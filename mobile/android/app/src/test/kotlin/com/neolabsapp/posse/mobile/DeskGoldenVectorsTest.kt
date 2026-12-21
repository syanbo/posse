package com.neolabsapp.posse.mobile

import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.BeforeClass
import org.junit.Test
import java.io.File
import javax.crypto.Cipher
import javax.crypto.spec.SecretKeySpec

class DeskGoldenVectorsTest {
    companion object {
        private lateinit var root: JSONObject

        @JvmStatic
        @BeforeClass
        fun loadVectors() {
            val path = System.getProperty("deskGolden")
                ?: File("../../testdata/desk/golden_vectors.json").absolutePath
            val file = File(path)
            assertTrue("缺少黄金样本文件: ${file.absolutePath}", file.isFile)
            root = JSONObject(file.readText())
        }

        private fun hex(s: String): ByteArray {
            if (s.isEmpty()) return ByteArray(0)
            val out = ByteArray(s.length / 2)
            for (i in out.indices) {
                out[i] = s.substring(i * 2, i * 2 + 2).toInt(16).toByte()
            }
            return out
        }

        private fun u64Hex(s: String): Long {
            val b = hex(s)
            assertEquals(8, b.size)
            return deskBeU64(b, 0)
        }
    }

    @Test
    fun aeadPacketsMatchGo() {
        val sec = root.getJSONObject("aead_packets")
        val keyMobile = SecretKeySpec(hex(sec.getString("to_mobile_key")), "AES")
        val keyMac = SecretKeySpec(hex(sec.getString("to_mac_key")), "AES")
        val sealCipher = Cipher.getInstance("AES/GCM/NoPadding")
        val openCipher = Cipher.getInstance("AES/GCM/NoPadding")

        val valid = sec.getJSONArray("valid")
        for (i in 0 until valid.length()) {
            val tc = valid.getJSONObject(i)
            val name = tc.getString("name")
            val dir = tc.getInt("dir").toByte()
            val kind = tc.getInt("kind")
            val counter = u64Hex(tc.getString("counter_hex"))
            val plain = hex(tc.getString("plain"))
            val wantPacket = hex(tc.getString("packet"))
            val key = if (dir == DESK_DIR_TO_MOBILE) keyMobile else keyMac

            val sealed = deskSealPacket(sealCipher, key, dir, kind, counter, plain)
            assertNotNull("seal $name", sealed)
            assertArrayEquals("seal bytes $name", wantPacket, sealed)

            val opened = deskOpenPacket(openCipher, key, dir, wantPacket)
            assertNotNull("open $name", opened)
            assertEquals("open kind $name", kind, opened!!.first)
            assertEquals("open counter $name", counter, opened.second)
            assertArrayEquals("open plain $name", plain, opened.third)
        }

        val invalid = sec.getJSONArray("invalid")
        for (i in 0 until invalid.length()) {
            val tc = invalid.getJSONObject(i)
            val name = tc.getString("name")
            val dir = tc.getInt("dir").toByte()
            val packet = hex(tc.getString("packet"))
            val key = if (dir == DESK_DIR_TO_MOBILE) keyMobile else keyMac
            assertNull("invalid $name must be rejected", deskOpenPacket(openCipher, key, dir, packet))
        }
    }

    @Test
    fun hevcDepacketizerMatchesGo() {
        val sec = root.getJSONObject("video_packetize")
        val hevc = sec.getJSONArray("hevc")
        for (i in 0 until hevc.length()) {
            val tc = hevc.getJSONObject(i)
            val name = tc.getString("name")
            val dep = HevcDepacketizer()
            val pkts = tc.getJSONArray("packets")
            var unit: AccessUnit? = null
            for (j in 0 until pkts.length()) {
                val res = dep.push(hex(pkts.getString(j)))
                if (j < pkts.length() - 1) {
                    assertNull("$name intermediate pkt $j should not emit", res)
                } else {
                    unit = res
                }
            }
            assertNotNull("$name final pkt should emit", unit)
            assertEquals("$name frame", tc.getLong("frame_number"), unit!!.frame)
            assertEquals("$name keyframe", tc.getBoolean("keyframe"), unit.key)
            assertEquals("$name ltr", tc.getBoolean("ltr"), unit.ltr)
            assertEquals("$name recovery", tc.getBoolean("recovery"), unit.recovery)

            val wantNals = tc.getJSONArray("expected_nals")
            assertEquals("$name nal count", wantNals.length(), unit.nals.size)
            for (k in 0 until wantNals.length()) {
                assertArrayEquals("$name nal[$k]", hex(wantNals.getString(k)), unit.nals[k])
            }
        }

        val invalid = sec.getJSONArray("hevc_invalid")
        for (i in 0 until invalid.length()) {
            val tc = invalid.getJSONObject(i)
            val dep = HevcDepacketizer()
            val pkts = tc.getJSONArray("packets")
            for (j in 0 until pkts.length()) {
                assertNull("invalid ${tc.getString("name")}", dep.push(hex(pkts.getString(j))))
            }
        }
    }

    @Test
    fun parityFecRecoversEverySingleDrop() {
        val sec = root.getJSONObject("parity_fec")
        val pktsArr = sec.getJSONArray("video_packets")
        val pkts = List(pktsArr.length()) { hex(pktsArr.getString(it)) }
        val parityPlain = hex(sec.getString("parity_plain"))
        val drops = sec.getJSONArray("drop_indices")

        val parsed = deskParseParityBlock(parityPlain)
        assertNotNull(parsed)
        assertEquals(sec.getInt("base_seq"), parsed!!.baseSeq)
        assertEquals(pkts.size, parsed.count)

        val primePkt = hex(sec.getString("prime_packet"))
        for (dIdx in 0 until drops.length()) {
            val drop = drops.getInt(dIdx)
            val delivered = ArrayList<AccessUnit>()
            val core = DeskReceiverCore(
                nack = true,
                sendPacket = { _, _ -> },
                deliverUnits = { units, _ -> delivered.addAll(units) },
                monoUsFn = { 1_000_000L },
                monoSecondsFn = { 100.0 },
            )
            core.receive(primePkt, 0.999)
            for (i in pkts.indices) {
                if (i == drop) continue
                core.receive(pkts[i], 1.0 + i * 0.001)
            }
            core.noteParity(parityPlain, 1.010)
            assertEquals("drop=$drop parityRecovered", 1, core.parityRecovered)
            assertEquals("drop=$drop delivered all 5 frames", listOf(99L, 100L, 101L, 102L, 103L), delivered.map { it.frame })
        }
    }

    @Test
    fun controlPacketsMatchGo() {
        val sec = root.getJSONObject("control_packets")
        val reports = sec.getJSONArray("reports")
        for (i in 0 until reports.length()) {
            val tc = reports.getJSONObject(i)
            val encoded = deskEncodeReport(
                highest = tc.getLong("highest"),
                loss = tc.getLong("loss"),
                packets = tc.getLong("packets"),
                queueUs = if (tc.getBoolean("has_queue")) tc.getLong("queue_us") else null,
                gapUs = tc.getLong("gap_us"),
                monoUs = tc.getString("mono_us").toLong(),
                ackFrame = tc.getLong("ack_frame"),
            )
            assertArrayEquals(tc.getString("name"), hex(tc.getString("plain")), encoded)
        }

        val beats = sec.getJSONArray("beats")
        for (i in 0 until beats.length()) {
            val tc = beats.getJSONObject(i)
            val info = deskDecodeBeat(hex(tc.getString("plain")))
            assertNotNull(info)
            assertEquals(tc.getString("timestamp").toLong(), info!!.timestamp)
            assertEquals(tc.getLong("input_ack"), info.inputAck)
            if (tc.getBoolean("has_echo")) {
                assertEquals(tc.getString("echo_mono_us").toLong(), info.echoMonoUs)
                assertEquals(tc.getLong("hold_us"), info.holdUs)
            } else {
                assertNull(info.echoMonoUs)
                assertNull(info.holdUs)
            }
        }

        val nack = sec.getJSONObject("nack")
        val seqsArr = nack.getJSONArray("seqs")
        val seqs = List(seqsArr.length()) { seqsArr.getInt(it) }
        assertArrayEquals(hex(nack.getString("plain")), deskEncodeNack(seqs))

        val refresh = sec.getJSONObject("keyframe_refresh")
        assertArrayEquals(hex(refresh.getString("plain")), deskEncodeRefreshKeyframe(refresh.getInt("rtt_ms")))
    }

    @Test
    fun relayHry1MatchesGo() {
        val sec = root.getJSONObject("relay_hry1")
        val token = hex(sec.getString("token"))
        assertArrayEquals(hex(sec.getString("register_phone")), deskRelayRegister(token))
        assertArrayEquals(hex(sec.getString("probe")), deskRelayProbe())
        assertArrayEquals(hex(sec.getString("punch")), deskRelayPunch())

        val v4 = sec.getJSONObject("probe_reply_v4")
        assertEquals(v4.getString("addr"), deskParseRelayProbeReply(hex(v4.getString("packet"))))
        val v6 = sec.getJSONObject("probe_reply_v6")
        assertEquals(v6.getString("addr"), deskParseRelayProbeReply(hex(v6.getString("packet"))))

        val invalid = sec.getJSONArray("probe_reply_invalid")
        for (i in 0 until invalid.length()) {
            assertNull("invalid[$i]", deskParseRelayProbeReply(hex(invalid.getString(i))))
        }
    }

    @Test
    fun replayWindowMatchesGo() {
        val steps = root.getJSONArray("replay_window")
        val replay = DeskReplay()
        for (i in 0 until steps.length()) {
            val step = steps.getJSONObject(i)
            val counter = u64Hex(step.getString("counter_hex"))
            assertEquals("replay[$i]", step.getBoolean("accept"), replay.accept(counter))
        }
    }

    @Test
    fun receiverTracesMatchGo() {
        val traces = root.getJSONArray("receiver_trace")
        for (i in 0 until traces.length()) {
            val tc = traces.getJSONObject(i)
            val name = tc.getString("name")
            val delivered = ArrayList<Long>()
            var nackCount = 0
            var refreshCount = 0
            var curMonoUs = 1_000_000L
            var curMonoSec = 100.0
            val core = DeskReceiverCore(
                nack = tc.getBoolean("nack"),
                sendPacket = { kind, plain ->
                    if (kind == DESK_KIND_NACK) nackCount++
                    if (kind == DESK_KIND_KEYFRAME && plain.isNotEmpty() && plain[0].toInt() == 1) refreshCount++
                },
                deliverUnits = { units, _ ->
                    for (u in units) delivered.add(u.frame)
                },
                monoUsFn = { curMonoUs },
                monoSecondsFn = { curMonoSec },
            )
            val steps = tc.getJSONArray("steps")
            for (j in 0 until steps.length()) {
                val st = steps.getJSONObject(j)
                val t = st.getDouble("t")
                curMonoSec = t
                if (st.has("mono_us") && st.getString("mono_us").isNotEmpty()) {
                    curMonoUs = st.getString("mono_us").toLong()
                }
                when (st.getString("op")) {
                    "video" -> core.receive(hex(st.getString("plain")), t)
                    "parity" -> core.noteParity(hex(st.getString("plain")), t)
                    "tail" -> core.noteTail(hex(st.getString("plain")), t)
                    "service" -> core.serviceMissing(t)
                    "beat" -> core.noteBeat(hex(st.getString("plain")))
                    "report" -> core.buildAndSendReport()
                }
            }
            val exp = tc.getJSONObject("expect")
            val wantFrames = jsonLongList(exp.getJSONArray("delivered_frames"))
            assertEquals("$name delivered_frames", wantFrames, delivered)
            assertEquals("$name loss_total", exp.getLong("loss_total"), core.lossTotal)
            assertEquals("$name parity_recovered", exp.getInt("parity_recovered"), core.parityRecovered)
            assertEquals("$name recoveries", exp.getInt("recoveries"), core.recoveries)
            assertEquals("$name ltr_recoveries", exp.getInt("ltr_recoveries"), core.ltrRecoveries)
            assertEquals("$name nack_count", exp.getInt("nack_count"), nackCount)
            assertEquals("$name refresh_count", exp.getInt("refresh_count"), refreshCount)
        }
    }

    @Test
    fun monotonicQueueDelayIndependentOfWallClock() {
        val reports = ArrayList<ByteArray>()
        var monoSec = 50.0
        val core = DeskReceiverCore(
            nack = true,
            sendPacket = { kind, plain ->
                if (kind == DESK_KIND_REPORT) reports.add(plain)
            },
            deliverUnits = { _, _ -> },
            monoUsFn = { (monoSec * 1_000_000.0).toLong() },
            monoSecondsFn = { monoSec },
        )
        val prime = hex(root.getJSONObject("parity_fec").getString("prime_packet"))
        val baseCapture = deskBeU64(prime, 9)
        fun makeFramePkt(frame: Long, seq: Int, captureNs: Long): ByteArray {
            val pkt = prime.copyOf()
            pkt[0] = (if (frame == 1L) 0x09 else 0x08).toByte()
            for (i in 0 until 8) pkt[1 + i] = (frame ushr (56 - 8 * i)).toByte()
            for (i in 0 until 8) pkt[9 + i] = (captureNs ushr (56 - 8 * i)).toByte()
            pkt[19] = (seq shr 8).toByte()
            pkt[20] = seq.toByte()
            return pkt
        }
        // 前 3 帧零额外排队，建立基线 floor
        for (i in 0 until 3) {
            monoSec = 50.0 + i * 0.016
            core.receive(makeFramePkt(1L + i, 10 + i, baseCapture + i * 16_000_000L), monoSec)
        }
        core.buildAndSendReport()
        // 后 3 帧增加 25ms 排队延迟
        for (i in 3 until 6) {
            monoSec = 50.0 + i * 0.016 + 0.025
            core.receive(makeFramePkt(1L + i, 10 + i, baseCapture + i * 16_000_000L), monoSec)
        }
        core.buildAndSendReport()
        assertEquals(2, reports.size)
        val q0 = deskBeU64(reports[0], 16)
        val flag0 = deskBeU64(reports[0], 24)
        val q1 = deskBeU64(reports[1], 16)
        val flag1 = deskBeU64(reports[1], 24)
        assertEquals(1L, flag0)
        assertEquals(1L, flag1)
        assertTrue("baseline queue should be ~0us, got $q0", q0 < 50L)
        assertTrue("queued report should be ~25000us, got $q1", q1 in 24_900L..25_100L)
    }

    private fun jsonLongList(arr: JSONArray): List<Long> =
        List(arr.length()) { arr.getLong(it) }
}
