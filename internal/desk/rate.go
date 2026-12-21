package desk

import (
	"math"
	"slices"
	"sort"
	"time"
)

const (
	// 差网络（4G、跨洋中转）也要撑住：RustDesk 能把码率压到好画质的十分之一上下。码率低到这一档时
	// 帧率跟着降（fpsFor），每帧分到的比特数不至于太少
	rateFloor = 400_000
	// rateCeil 是默认（手机）直连上限，desktopRateCeil 是桌面 4K/120fps 直连上限，relayCeil 是中转上限。
	rateCeil        = 40_000_000
	desktopRateCeil = 60_000_000
	relayCeil       = 20_000_000
	// DesktopMaxBitrate 导出给常驻进程在桌面端观看高分/高刷画面时配置直连上限。
	DesktopMaxBitrate uint32 = desktopRateCeil
	rateWindow               = time.Second
	rateHold                 = 500 * time.Millisecond
	rateStable               = 2 * time.Second
	// 排队超过它算堵。Wi-Fi 平时抖十几毫秒，远程桌面多排 40 毫秒手上就能感觉到
	rateQueueLate = 40 * time.Millisecond
	// 一秒里至少这么多条报告带着排队延迟才判断排队：画面静止时一秒只有一两帧，画面一变的那个大帧
	// 本来就要发好一会儿，只凭它会把没丢包的直连一路降下去（日志里 packets=2 late=true 那种）
	rateQueueSamples = 3
	// 样本不够时每一条都排了这么久才算堵：慢链路上一秒只挤得过一两帧，不能因此不判断
	rateQueueStuck = 200 * time.Millisecond
	// 5G TDD/DRX 锯齿抖动豁免参数：
	// 排队中位数处于 (40ms, 120ms] 且无真实高丢包（<=1%）时，若剔除 ownDelay 掩码样本后仍至少有 6 个样本、
	// 其中 >=25% 回落至 <=20ms（周期性排空）且四分位距 p75-p25 >= 20ms，则视为瞬时锯齿抖动，
	// 最多连续豁免 2 个 1s 窗口（期间冻结码率上爬）；发生真实降码率后 5s 冷却期内禁止豁免，防振荡拥塞退让变慢。
	rateQueueHardLate       = 120 * time.Millisecond
	rateSawtoothMinSamples  = 6
	rateSawtoothLowQueue    = 20 * time.Millisecond
	rateSawtoothLowPct      = 25
	rateSawtoothMinIQR      = 20 * time.Millisecond
	rateSawtoothMaxStreak   = 2
	rateSawtoothCutCooldown = 5 * time.Second
)

// 码率降到这个画面满码率（PictureBitrate）的这些比例以下时，把采集帧率降到对应值（RustDesk 也是
// 先降码率、再降帧率）：同样的码率，每秒帧数少，每帧就清楚。按比例而不是按绝对码率：小画面 1.5 Mbps
// 跑 60 帧绰绰有余。1920 宽的画面大约是 3、1.5、0.8 Mbps。往回升要高出档位 30%，免得在边界上来回切。
// 这里定的是采集的上限，不是实际帧率：低延迟码率控制有画质下限，每帧预算不够时编码器整帧丢掉。
// 台架（TestDeskBench、TestDeskQuality，2 行彩色字符每帧全换）上 15 帧 800 kbps 全尺寸只出 7.5 帧、
// 10 帧 400 kbps 只出 3 到 5 帧，大约是上限的四到五成；码率充足时（15、30 帧 8 Mbps）出满。
var fpsLadder = []struct {
	percent uint64
	fps     uint32
}{
	{35, 60},
	{17, 30},
	{9, 15},
	{0, 10},
}

// fpsFor 是码率 bitrate 下该用的帧率上限，full 是这个画面的满码率，cur 是现在的上限。
func fpsFor(bitrate, full, cur uint32) uint32 {
	for _, step := range fpsLadder {
		need := uint64(full) * step.percent / 100
		if step.fps > cur {
			need = need * 13 / 10
		}
		if uint64(bitrate) >= need {
			return step.fps
		}
	}
	return fpsLadder[len(fpsLadder)-1].fps
}

// rateState 按大约 1 秒的接收报告调码率。
// 单个 100ms 报告里丢一个包就会超过 2%，不能按它降；降完至少隔 rateHold 再降。
// 连续 rateStable 没有拥塞之后，每个窗口加 5%，不超过上限。
// 加码率还要这一窗口真的跑了码率的四分之一以上：画面静止时几乎没有包，没丢包不说明链路扛得住，
// 一直往上加，画面一动就按虚高的码率发。
type rateState struct {
	bitrate uint32
	maxBit  uint32
	stable  time.Time
	lastCut time.Time
	lastUp  time.Time
	winAt   time.Time
	loss    uint32
	packets uint32
	gaps    []time.Duration
	// 手机报的排队延迟（含是否处于本端关键帧 ownDelay > 20ms 期间的标记）。有它就按它判断排队，不再看帧间隔
	queues []queueSample
	// peak 是这一轮降码率之前的水平。好转后不到它的一半就每次加 25%、加到一半为止，快快回去（RustDesk 也是
	// 先回到拥堵前的水平）；快速加上去 5 秒内又堵了，说明链路真变差了，目标降到当时的码率。fastAt 是最近一次快速加的时刻
	peak           uint32
	fastAt         time.Time
	sawtoothStreak int
}

const (
	rateFastGuard        = 5 * time.Second
	rateOwnDelayMaskEdge = 20 * time.Millisecond
)

type queueSample struct {
	q       time.Duration
	ownMask bool
}

type queueDist struct {
	n   int
	own int
	min time.Duration
	p25 time.Duration
	p50 time.Duration
	p75 time.Duration
	max time.Duration
}

type rateDecision struct {
	bitrate   uint32
	from      uint32
	changed   bool
	evaluated bool
	congested bool
	sawtooth  bool
	loss      float64
	packets   uint32
	late      bool
	gap       time.Duration
	queue     time.Duration
	qdist     queueDist
}

// addQueue 收进一条报告里的排队延迟：每帧到达减采集，比最近 10 秒最顺的时候多出来的部分。
func (r *rateState) addQueue(q time.Duration) {
	r.addQueueWithOwn(q, 0)
}

// addQueueWithOwn 收进扣减本端 ownDelay 后的排队延迟，并标记是否处于 ownDelay > 20ms 窗口内。
func (r *rateState) addQueueWithOwn(q, own time.Duration) {
	r.queues = append(r.queues, queueSample{q: q, ownMask: own > rateOwnDelayMaskEdge})
}

// setCeiling 换上限（换了线路），码率超过新上限就压下来，其余记录不动。
func (r *rateState) setCeiling(maxBit uint32) {
	if maxBit == 0 {
		maxBit = rateCeil
	}
	if maxBit > desktopRateCeil {
		maxBit = desktopRateCeil
	}
	r.maxBit = maxBit
	r.bitrate = min(r.bitrate, maxBit)
	r.peak = min(r.peak, maxBit)
}

func (r *rateState) reset(now time.Time, bitrate, maxBit uint32) {
	if maxBit == 0 {
		maxBit = rateCeil
	}
	if maxBit > desktopRateCeil {
		maxBit = desktopRateCeil
	}
	if bitrate < rateFloor {
		bitrate = rateFloor
	}
	if bitrate > maxBit {
		bitrate = maxBit
	}
	*r = rateState{bitrate: bitrate, maxBit: maxBit, stable: now, winAt: now}
}

// add 收进一条 100ms 报告。窗口凑满大约 1 秒才做一次决定。
func (r *rateState) add(now time.Time, loss, packets uint32, gap, sendGap time.Duration) rateDecision {
	if r.winAt.IsZero() {
		r.reset(now, r.bitrate, r.maxBit)
	}
	r.loss += loss
	r.packets += packets
	// 画面停住时帧间隔会到几百毫秒，那不是排队变长；下限 4ms 以兼容 120fps（采集间隔 ~7.08ms）。
	if gap >= 4*time.Millisecond && gap < 100*time.Millisecond {
		r.gaps = append(r.gaps, gap)
	}
	d := rateDecision{bitrate: r.bitrate, from: r.bitrate}
	if now.Sub(r.winAt) < rateWindow {
		return d
	}
	d.evaluated = true
	d.packets = r.packets
	if total := uint64(r.loss) + uint64(r.packets); total > 0 {
		d.loss = float64(r.loss) / float64(total)
	}
	d.gap = medianGap(r.gaps)
	if len(r.queues) > 0 {
		d.qdist = summarizeQueueDist(r.queues)
		d.queue = d.qdist.p50
		if len(r.queues) >= rateQueueSamples {
			d.late = d.queue > rateQueueLate
		} else {
			d.late = d.qdist.min > rateQueueStuck
		}
	} else {
		d.late = queueLate(r.gaps, sendGap)
	}
	over := lossClearlyOver(r.loss, r.packets)
	// 5G 锯齿抖动豁免：仅在排队超 40ms 但未超硬顶 120ms、低丢包（<=1%）、非降码率 5s 冷却期且连续豁免未超上限时判定。
	if d.late && !over && len(r.queues) >= rateSawtoothMinSamples && d.queue <= rateQueueHardLate &&
		r.loss*100 <= r.packets && r.sawtoothStreak < rateSawtoothMaxStreak &&
		(r.lastCut.IsZero() || now.Sub(r.lastCut) >= rateSawtoothCutCooldown) &&
		isSawtoothJitter(r.queues) {
		d.sawtooth = true
		d.late = false
		r.sawtoothStreak++
		// 锯齿豁免期间仅免于降码率，同时冻结上爬，避免在抖动链路继续推高码率
		r.stable = now
	}
	d.congested = over || d.late
	next := r.bitrate
	if d.congested {
		if r.lastCut.IsZero() || now.Sub(r.lastCut) >= rateHold {
			if r.bitrate > r.peak {
				r.peak = r.bitrate
			}
			if !r.fastAt.IsZero() && now.Sub(r.fastAt) < rateFastGuard {
				r.peak = r.bitrate
			}
			r.fastAt = time.Time{}
			next = r.bitrate * 3 / 4
			r.lastCut = now
			r.stable = now
			r.lastUp = time.Time{}
			r.sawtoothStreak = 0
		}
	} else {
		if !d.sawtooth {
			r.sawtoothStreak = 0
		}
		if now.Sub(r.stable) >= rateStable && r.bitrate < r.maxBit && (r.lastUp.IsZero() || now.Sub(r.lastUp) >= time.Second) &&
			carried(r.packets, now.Sub(r.winAt))*4 >= uint64(r.bitrate) {
			next = r.bitrate + r.bitrate/20
			// 只在不到目标一半时快加、最多加到一半：普通的一次砍四分之一不触发，剩下的照常 5% 一步步试
			if half := r.peak / 2; r.bitrate < half {
				next = min(r.bitrate+r.bitrate/4, half)
				r.fastAt = now
			}
			if next > r.maxBit {
				next = r.maxBit
			}
			r.lastUp = now
		}
	}
	if next < rateFloor {
		next = rateFloor
	}
	if r.maxBit > 0 && next > r.maxBit {
		next = r.maxBit
	} else if next > desktopRateCeil {
		next = desktopRateCeil
	}
	d.changed = next != r.bitrate
	d.from = r.bitrate
	r.bitrate = next
	d.bitrate = next
	r.loss = 0
	r.packets = 0
	r.gaps = r.gaps[:0]
	r.queues = r.queues[:0]
	r.winAt = now
	return d
}

// lossClearlyOver 判断这一窗口的丢包是不是明显高于 2%。
// packets 是收到的包，loss 是序号缺口，丢包率 = loss / (loss+packets)。
// 用 loss/packets 时，缺口比收到的还多，比例会大于 1，标准差变成 NaN，反而判定成没拥塞。
// 2% 的随机丢包在 1 秒里会抖到 2% 以上。观测比例减去大约两个标准差后仍超过 2%，
// 才当成链路堵了；刚好贴着 2% 不降，否则会一路砍到下限。
func lossClearlyOver(loss, packets uint32) bool {
	total := uint64(loss) + uint64(packets)
	if total < 50 || loss == 0 {
		return false
	}
	p := float64(loss) / float64(total)
	if p <= 0.02 {
		return false
	}
	if p >= 1 {
		return true
	}
	sd := math.Sqrt(p * (1 - p) / float64(total))
	return p-2*sd > 0.02
}

func queueLate(gaps []time.Duration, sendGap time.Duration) bool {
	if len(gaps) < 5 {
		return false
	}
	if sendGap <= 0 {
		sendGap = 17 * time.Millisecond
	}
	return medianGap(gaps) > sendGap+15*time.Millisecond
}

// isSawtoothJitter 判断非 ownDelay 掩码样本是否呈现周期性排空且宽幅振荡特征（5G TDD/DRX 锯齿抖动）。
// 剔除 ownDelay > 20ms 期间被压零的样本，避免真实持续拥塞在关键帧后被误判为排空。
func isSawtoothJitter(samples []queueSample) bool {
	valid := make([]time.Duration, 0, len(samples))
	low := 0
	for _, s := range samples {
		if s.ownMask {
			continue
		}
		valid = append(valid, s.q)
		if s.q <= rateSawtoothLowQueue {
			low++
		}
	}
	n := len(valid)
	if n < rateSawtoothMinSamples {
		return false
	}
	if low*100 < n*rateSawtoothLowPct {
		return false
	}
	slices.Sort(valid)
	p25 := valid[n/4]
	p75 := valid[(n*3)/4]
	return p75-p25 >= rateSawtoothMinIQR
}

func summarizeQueueDist(samples []queueSample) queueDist {
	if len(samples) == 0 {
		return queueDist{}
	}
	vals := make([]time.Duration, len(samples))
	own := 0
	for i, s := range samples {
		vals[i] = s.q
		if s.ownMask {
			own++
		}
	}
	slices.Sort(vals)
	n := len(vals)
	return queueDist{
		n:   n,
		own: own,
		min: vals[0],
		p25: vals[n/4],
		p50: vals[n/2],
		p75: vals[(n*3)/4],
		max: vals[n-1],
	}
}

func medianGap(gaps []time.Duration) time.Duration {
	if len(gaps) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), gaps...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[len(s)/2]
}

// carried 是这一窗口收到的包折成的每秒比特数，按每个包都满 PacketLimit 算，偏高。
func carried(packets uint32, window time.Duration) uint64 {
	if window <= 0 {
		return 0
	}
	return uint64(packets) * PacketLimit * 8 * uint64(time.Second) / uint64(window)
}
