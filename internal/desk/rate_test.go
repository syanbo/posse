package desk

import (
	"math/rand/v2"
	"testing"
	"time"
)

func TestRateRisesFivePercentPerSecond(t *testing.T) {
	var r rateState
	t0 := time.Unix(1_700_000_000, 0)
	r.reset(t0, 4_000_000, rateCeil)
	now := t0
	var got []uint32
	for range 6 {
		now = now.Add(time.Second)
		d := r.add(now, 0, 500, 16*time.Millisecond, 16*time.Millisecond)
		got = append(got, d.bitrate)
	}
	want := []uint32{4_000_000, 4_200_000, 4_410_000, 4_630_500, 4_862_025, 5_105_126}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("bitrate series %v, want %v", got, want)
		}
	}
}

func TestRateHoldAfterCut(t *testing.T) {
	var r rateState
	t0 := time.Unix(1_700_000_000, 0)
	r.reset(t0.Add(-time.Second), 8_000_000, rateCeil)
	d := r.add(t0, 200, 400, 0, 16*time.Millisecond)
	if !d.changed || d.bitrate != 6_000_000 {
		t.Fatalf("first cut: %+v", d)
	}
	r.winAt = t0.Add(-time.Second)
	d = r.add(t0.Add(200*time.Millisecond), 200, 400, 0, 16*time.Millisecond)
	if d.changed {
		t.Fatalf("cut again inside 500ms: %+v", d)
	}
	r.winAt = t0.Add(200 * time.Millisecond).Add(-time.Second)
	d = r.add(t0.Add(700*time.Millisecond), 200, 400, 0, 16*time.Millisecond)
	if !d.changed || d.bitrate != 4_500_000 {
		t.Fatalf("cut after the hold: %+v", d)
	}
}

func TestHeavyLossStillCuts(t *testing.T) {
	var r rateState
	t0 := time.Unix(1_700_000_000, 0)
	r.reset(t0, 8_000_000, rateCeil)
	// 收到 200、缺口 2000。loss/packets 会大于 1，不能因此当成没有丢包。
	d := r.add(t0.Add(time.Second), 2000, 200, 16*time.Millisecond, 16*time.Millisecond)
	if !d.congested || !d.changed || d.bitrate != 6_000_000 {
		t.Fatalf("heavy loss: %+v", d)
	}
}

func TestQueueDelayUsesTheWindow(t *testing.T) {
	var r rateState
	t0 := time.Unix(1_700_000_000, 0)
	r.reset(t0, 4_000_000, rateCeil)
	for i := range 9 {
		r.add(t0.Add(time.Duration(i)*100*time.Millisecond), 0, 50, 16*time.Millisecond, 16*time.Millisecond)
	}
	d := r.add(t0.Add(time.Second), 0, 50, 80*time.Millisecond, 16*time.Millisecond)
	if d.changed || d.late {
		t.Fatalf("one late report in the second: %+v", d)
	}
	base := t0.Add(time.Second)
	for i := range 9 {
		r.add(base.Add(time.Duration(i)*100*time.Millisecond), 0, 50, 40*time.Millisecond, 16*time.Millisecond)
	}
	d = r.add(base.Add(time.Second), 0, 50, 40*time.Millisecond, 16*time.Millisecond)
	if !d.late || !d.changed || d.bitrate != 3_000_000 {
		t.Fatalf("sustained queue delay: %+v", d)
	}
}

func TestTwoPercentNoiseDoesNotCut(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	var r rateState
	t0 := time.Unix(1_700_000_000, 0)
	r.reset(t0, 4_000_000, rateCeil)
	now := t0
	for range 30 {
		now = now.Add(time.Second)
		loss := 0
		for range 500 {
			if rng.Float64() < 0.02 {
				loss++
			}
		}
		d := r.add(now, uint32(loss), uint32(500-loss), 16*time.Millisecond, 16*time.Millisecond)
		if d.changed && d.bitrate < d.from {
			t.Fatalf("cut on 2%% noise: %+v", d)
		}
	}
	if r.bitrate <= 4_000_000 {
		t.Fatalf("bitrate did not rise, got %d", r.bitrate)
	}
}

func TestRateSettlesBelowAFiveMegabitCap(t *testing.T) {
	var r rateState
	startBit := PictureBitrate(1920, 1080)
	t0 := time.Unix(1_700_000_000, 0)
	r.reset(t0, startBit, rateCeil)
	const link = 5_000_000
	now := t0
	var limited []uint32
	for i := range 30 {
		now = now.Add(time.Second)
		br := r.bitrate
		lossRate := 0.02
		if br > link {
			over := float64(br-link) / float64(br)
			lossRate = over + 0.02*(1-over)
		}
		sent := uint32(600)
		loss := uint32(lossRate * float64(sent))
		if loss > sent {
			loss = sent
		}
		d := r.add(now, loss, sent-loss, 16*time.Millisecond, 16*time.Millisecond)
		if i >= 8 {
			limited = append(limited, d.bitrate)
		}
	}
	for _, b := range limited {
		if b < 3_000_000 || b > 5_200_000 {
			t.Fatalf("bitrate %d left 3–5.2 Mbps during the cap: %v", b, limited)
		}
	}
	if limited[0] <= rateFloor {
		t.Fatalf("stuck at the floor: %v", limited)
	}
	unlimitAt := now
	var back time.Duration
	for range 20 {
		now = now.Add(time.Second)
		d := r.add(now, 12, 600, 16*time.Millisecond, 16*time.Millisecond)
		if back == 0 && d.bitrate >= startBit {
			back = now.Sub(unlimitAt)
		}
	}
	if back == 0 || back > 20*time.Second {
		t.Fatalf("returned to start %d in %s, now %d", startBit, back, r.bitrate)
	}
}

func TestIdleScreenDoesNotRaiseRate(t *testing.T) {
	var r rateState
	t0 := time.Unix(1_700_000_000, 0)
	r.reset(t0, 8_000_000, rateCeil)
	now := t0
	// 画面静止：每秒只有十几个包，没丢包也不加
	for range 10 {
		now = now.Add(time.Second)
		if d := r.add(now, 0, 12, 0, 16*time.Millisecond); d.changed {
			t.Fatalf("raised on an idle window: %+v", d)
		}
	}
	// 画面动起来、链路扛得住，照常加
	now = now.Add(time.Second)
	if d := r.add(now, 0, 800, 16*time.Millisecond, 16*time.Millisecond); !d.changed || d.bitrate != 8_400_000 {
		t.Fatalf("busy window: %+v", d)
	}
}

// 帧率忽高忽低（看终端时一秒十几帧）不是排队：手机报了排队延迟就只看它
func TestQueueDelayOverridesFrameGaps(t *testing.T) {
	var r rateState
	t0 := time.Unix(1_700_000_000, 0)
	r.reset(t0, 8_000_000, rateCeil)
	now := t0
	for range 10 {
		for range 10 {
			now = now.Add(100 * time.Millisecond)
			r.addQueue(5 * time.Millisecond)
			if d := r.add(now, 0, 30, 68*time.Millisecond, 17*time.Millisecond); d.evaluated && d.congested {
				t.Fatalf("variable frame rate taken for congestion: %+v", d)
			}
		}
	}
	// 真排队：每帧多排 80 毫秒
	for range 10 {
		now = now.Add(100 * time.Millisecond)
		r.addQueue(80 * time.Millisecond)
		if d := r.add(now, 0, 600, 17*time.Millisecond, 17*time.Millisecond); d.evaluated {
			if !d.late || !d.changed || d.bitrate >= d.from {
				t.Fatalf("queue not cut: %+v", d)
			}
			return
		}
	}
	t.Fatal("no decision")
}

// 码率低到满码率的档位比例以下就降帧率，往回升要高出档位 30%
func TestFPSFollowsBitrate(t *testing.T) {
	const full = 8_600_000 // 1920x1246
	for _, c := range []struct {
		bitrate, cur, want uint32
	}{
		{8_000_000, 60, 60},
		{2_000_000, 60, 30},
		{1_000_000, 30, 15},
		{500_000, 15, 10},
		{400_000, 10, 10},
		// 回升：刚过档位不升，高出 30% 才升；先升到够得着的那一档
		{1_600_000, 15, 15},
		{2_000_000, 15, 30},
		{1_100_000, 10, 15},
		{3_100_000, 30, 30},
		{4_000_000, 30, 60},
	} {
		if got := fpsFor(c.bitrate, full, c.cur); got != c.want {
			t.Errorf("fpsFor(%d, %d) = %d, want %d", c.bitrate, c.cur, got, c.want)
		}
	}
}

// 堵到下限后链路恢复：先快快回到原来一半，一分钟内回到 30 帧那一档；链路真的只剩 1 Mbps 时，
// 快加撞上拥堵就收手，不会每隔几秒冲一次
func TestRateRecoversFastAfterADeepCut(t *testing.T) {
	full := PictureBitrate(1920, 1246)
	run := func(link uint32) []uint32 {
		var r rateState
		t0 := time.Unix(1_700_000_000, 0)
		r.reset(t0, full, rateCeil)
		now := t0
		// 先堵 20 秒，降到下限
		for range 20 {
			now = now.Add(time.Second)
			r.add(now, 300, 300, 16*time.Millisecond, 16*time.Millisecond)
		}
		if r.bitrate != rateFloor {
			t.Fatalf("not at the floor: %d", r.bitrate)
		}
		var trace []uint32
		for range 60 {
			now = now.Add(time.Second)
			var loss uint32
			if r.bitrate > link {
				loss = 100
			}
			// 包数够多，说明这一窗口真的跑了码率
			d := r.add(now, loss, uint32(r.bitrate/8/PacketLimit)+1, 16*time.Millisecond, 16*time.Millisecond)
			trace = append(trace, d.bitrate)
		}
		return trace
	}
	open := run(rateCeil)
	at30 := -1
	for i, b := range open {
		if fpsFor(b, full, 15) == 30 {
			at30 = i
			break
		}
	}
	if at30 < 0 || at30 > 60 {
		t.Fatalf("did not get back to 30 fps within a minute: %v", open)
	}
	slow := run(1_000_000)
	over := 0
	for _, b := range slow[20:] {
		if b > 1_300_000 {
			over++
		}
	}
	if over > 3 {
		t.Fatalf("kept overshooting a 1 Mbps link: %v", slow)
	}
}

// 画面静止时一秒只来一个大帧，它自己发得久不算排队，不降码率
func TestSingleBigFrameNotCongestion(t *testing.T) {
	var r rateState
	t0 := time.Unix(1_700_000_000, 0)
	r.reset(t0, 8_000_000, rateCeil)
	now := t0
	for i := range 10 {
		now = now.Add(100 * time.Millisecond)
		var packets uint32
		if i == 3 {
			r.addQueue(60 * time.Millisecond)
			packets = 4
		}
		if d := r.add(now, 0, packets, 0, 17*time.Millisecond); d.evaluated && (d.late || d.changed) {
			t.Fatalf("one big frame taken for congestion: %+v", d)
		}
	}
}

// 慢链路上一秒只挤过两帧、每帧都排了好几百毫秒，样本少也算堵
func TestFewStuckFramesAreCongestion(t *testing.T) {
	var r rateState
	t0 := time.Unix(1_700_000_000, 0)
	r.reset(t0, 8_000_000, rateCeil)
	now := t0
	for i := range 10 {
		now = now.Add(100 * time.Millisecond)
		if i == 2 || i == 7 {
			r.addQueue(400 * time.Millisecond)
		}
		if d := r.add(now, 0, 3, 0, 17*time.Millisecond); d.evaluated {
			if !d.late || !d.changed {
				t.Fatalf("stuck frames not cut: %+v", d)
			}
			return
		}
	}
	t.Fatal("no decision")
}

func TestRateQueueDistributionStats(t *testing.T) {
	var r rateState
	t0 := time.Unix(1_700_000_000, 0)
	r.reset(t0, 8_000_000, rateCeil)
	samples := []struct {
		q, own time.Duration
	}{
		{80 * time.Millisecond, 0},
		{10 * time.Millisecond, 0},
		{50 * time.Millisecond, 0},
		{0, 35 * time.Millisecond},
		{60 * time.Millisecond, 0},
		{20 * time.Millisecond, 0},
		{70 * time.Millisecond, 0},
		{30 * time.Millisecond, 25 * time.Millisecond},
	}
	now := t0
	var last rateDecision
	for i, s := range samples {
		now = t0.Add(time.Duration(i+1) * 150 * time.Millisecond)
		r.addQueueWithOwn(s.q, s.own)
		if d := r.add(now, 0, 60, 16*time.Millisecond, 16*time.Millisecond); d.evaluated {
			last = d
		}
	}
	if !last.evaluated {
		t.Fatal("expected evaluated decision")
	}
	// 8 个样本中前 7 个落在 1.05s 评估窗内（t=150..1050ms）：[0, 10, 20, 50, 60, 70, 80]ms，其中 own>20ms 有 1 个
	if last.qdist.n != 7 || last.qdist.own != 1 {
		t.Fatalf("unexpected qdist count: %+v", last.qdist)
	}
	if last.qdist.min != 0 || last.qdist.p25 != 10*time.Millisecond || last.qdist.p50 != 50*time.Millisecond ||
		last.qdist.p75 != 70*time.Millisecond || last.qdist.max != 80*time.Millisecond {
		t.Fatalf("unexpected qdist quantiles: %+v", last.qdist)
	}
	if last.queue != last.qdist.p50 {
		t.Fatalf("queue %s != p50 %s", last.queue, last.qdist.p50)
	}
}

// feedQueueWindow 按 100ms 步进喂入一组队列样本并触发 1 个完整 1s 评估窗口。
func feedQueueWindow(r *rateState, now time.Time, loss uint32, packets uint32, samples []queueSample) (time.Time, rateDecision) {
	var d rateDecision
	perPkt := packets / uint32(len(samples))
	remPkt := packets % uint32(len(samples))
	for i, s := range samples {
		now = now.Add(100 * time.Millisecond)
		r.addQueueWithOwn(s.q, s.ownMaskDuration())
		l := uint32(0)
		if i == 0 {
			l = loss
		}
		p := perPkt
		if i == 0 {
			p += remPkt
		}
		if res := r.add(now, l, p, 16*time.Millisecond, 16*time.Millisecond); res.evaluated {
			d = res
		}
	}
	return now, d
}

func (s queueSample) ownMaskDuration() time.Duration {
	if s.ownMask {
		return 30 * time.Millisecond
	}
	return 0
}

func sawtoothWindowSamples() []queueSample {
	return []queueSample{
		{q: 6 * time.Millisecond},
		{q: 10 * time.Millisecond},
		{q: 14 * time.Millisecond},
		{q: 60 * time.Millisecond},
		{q: 72 * time.Millisecond},
		{q: 68 * time.Millisecond},
		{q: 78 * time.Millisecond},
		{q: 12 * time.Millisecond},
		{q: 70 * time.Millisecond},
		{q: 65 * time.Millisecond},
	}
}

func TestSawtoothJitterExemptsAndFreezesRampUp(t *testing.T) {
	var r rateState
	t0 := time.Unix(1_700_000_000, 0)
	r.reset(t0.Add(-5*time.Second), 8_000_000, rateCeil)
	r.winAt = t0
	// 窗 1：锯齿抖动 + 0.5% 偶发丢包 -> 豁免不降码率，且冻结上爬
	now, d1 := feedQueueWindow(&r, t0, 2, 400, sawtoothWindowSamples())
	if !d1.sawtooth || d1.congested || d1.changed || d1.bitrate != 8_000_000 {
		t.Fatalf("window 1 should exempt sawtooth and freeze bitrate: %+v", d1)
	}
	// 窗 2：连续第 2 次豁免 -> 仍豁免不降
	now, d2 := feedQueueWindow(&r, now, 0, 400, sawtoothWindowSamples())
	if !d2.sawtooth || d2.congested || d2.changed || d2.bitrate != 8_000_000 {
		t.Fatalf("window 2 should still exempt sawtooth: %+v", d2)
	}
	// 窗 3：连续第 3 次超上限 -> 不再豁免，触发真实降码率，并进入 5s 冷却期
	now, d3 := feedQueueWindow(&r, now, 0, 400, sawtoothWindowSamples())
	if d3.sawtooth || !d3.congested || !d3.changed || d3.bitrate != 6_000_000 {
		t.Fatalf("window 3 should break streak and cut: %+v", d3)
	}
	// 窗 4（距上次降码率仅 1s，仍在 5s 冷却期内）：不再立刻重新豁免，继续退让
	_, d4 := feedQueueWindow(&r, now, 0, 400, sawtoothWindowSamples())
	if d4.sawtooth || !d4.congested || !d4.changed || d4.bitrate != 4_500_000 {
		t.Fatalf("window 4 inside 5s cooldown must not exempt: %+v", d4)
	}
}

func TestOwnDelayZeroedSamplesDoNotTriggerSawtoothExemption(t *testing.T) {
	var r rateState
	t0 := time.Unix(1_700_000_000, 0)
	r.reset(t0, 8_000_000, rateCeil)
	// 真实持续拥塞（60-70ms），但 3 个样本被 ownDelay > 20ms 压成 0ms：必须剔除掩码样本后判定为真拥塞
	samples := []queueSample{
		{q: 0, ownMask: true},
		{q: 0, ownMask: true},
		{q: 0, ownMask: true},
		{q: 62 * time.Millisecond},
		{q: 65 * time.Millisecond},
		{q: 68 * time.Millisecond},
		{q: 64 * time.Millisecond},
		{q: 66 * time.Millisecond},
		{q: 70 * time.Millisecond},
		{q: 63 * time.Millisecond},
	}
	_, d := feedQueueWindow(&r, t0, 0, 400, samples)
	if d.sawtooth || !d.congested || !d.changed || d.bitrate != 6_000_000 {
		t.Fatalf("ownDelay-zeroed congestion must cut bitrate, got %+v", d)
	}
}

func TestSawtoothRejectsHardLateAndRealLoss(t *testing.T) {
	var r rateState
	t0 := time.Unix(1_700_000_000, 0)
	r.reset(t0, 8_000_000, rateCeil)
	// 中位数 > 120ms 硬顶 -> 不豁免
	hardLate := []queueSample{
		{q: 5 * time.Millisecond},
		{q: 8 * time.Millisecond},
		{q: 10 * time.Millisecond},
		{q: 140 * time.Millisecond},
		{q: 150 * time.Millisecond},
		{q: 145 * time.Millisecond},
		{q: 160 * time.Millisecond},
		{q: 12 * time.Millisecond},
		{q: 155 * time.Millisecond},
		{q: 135 * time.Millisecond},
	}
	_, d := feedQueueWindow(&r, t0, 0, 400, hardLate)
	if d.sawtooth || !d.congested || !d.changed {
		t.Fatalf("hard-late median >120ms must not exempt: %+v", d)
	}

	// 丢包 > 1% -> 不豁免
	r.reset(t0, 8_000_000, rateCeil)
	_, dLoss := feedQueueWindow(&r, t0, 6, 400, sawtoothWindowSamples())
	if dLoss.sawtooth || !dLoss.congested || !dLoss.changed {
		t.Fatalf("loss >1%% must not exempt sawtooth: %+v", dLoss)
	}
}
