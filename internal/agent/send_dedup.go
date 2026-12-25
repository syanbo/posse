package agent

import (
	"context"
	"sync"
	"time"
)

const (
	// DefaultSendDedupTTL 是 terminal.send 请求 ID 的默认短期幂等去重窗口。
	DefaultSendDedupTTL = 60 * time.Second
	// DefaultSendDedupMaxPerTerminal 限制单个终端最多保留的已完成去重记录数。
	DefaultSendDedupMaxPerTerminal = 128
	// DefaultSendDedupMaxTerminals 限制去重器最多跟踪的终端桶数量，防止历史终端堆积占内存。
	DefaultSendDedupMaxTerminals = 256
	// MaxSendRequestIDLen 限制单个 requestId 的最大字节长度，防止超长键滥用内存。
	MaxSendRequestIDLen = 128
)

type sendDedupEntry struct {
	key       string
	value     any
	expiresAt time.Time
}

type sendDedupFlight struct {
	done      chan struct{}
	committed bool
	value     any
}

type sendDedupBucket struct {
	entries  map[string]sendDedupEntry
	order    []string
	inflight map[string]*sendDedupFlight
	lastUsed time.Time
}

// SendDeduper 为 terminal.send 提供按终端维度的短期有界幂等去重，支持并发同 requestId 合并等待。
// 零值可直接使用（采用默认 TTL 与容量上限）。
type SendDeduper struct {
	mu             sync.Mutex
	ttl            time.Duration
	maxPerTerminal int
	maxTerminals   int
	nowFn          func() time.Time
	buckets        map[string]*sendDedupBucket
}

// NewSendDeduper 创建指定 TTL 与容量上限的请求去重器；非正数参数自动回落默认值。
func NewSendDeduper(ttl time.Duration, maxPerTerminal, maxTerminals int) *SendDeduper {
	return &SendDeduper{
		ttl:            ttl,
		maxPerTerminal: maxPerTerminal,
		maxTerminals:   maxTerminals,
	}
}

func (d *SendDeduper) now() time.Time {
	if d.nowFn != nil {
		return d.nowFn()
	}
	return time.Now()
}

func (d *SendDeduper) effectiveTTL() time.Duration {
	if d.ttl > 0 {
		return d.ttl
	}
	return DefaultSendDedupTTL
}

func (d *SendDeduper) effectiveMaxPerTerminal() int {
	if d.maxPerTerminal > 0 {
		return d.maxPerTerminal
	}
	return DefaultSendDedupMaxPerTerminal
}

func (d *SendDeduper) effectiveMaxTerminals() int {
	if d.maxTerminals > 0 {
		return d.maxTerminals
	}
	return DefaultSendDedupMaxTerminals
}

// SendDedupClaim 表示调用方已取得该 (terminalID, requestID) 的执行权。
// 成功提交后调用 Commit(value)，未成功返回前必须调用 Abort()（可配合 defer）。
type SendDedupClaim struct {
	d          *SendDeduper
	terminalID string
	key        string
	flight     *sendDedupFlight
	once       sync.Once
}

// Begin 尝试开始或复用一个带 requestID 的发送请求。
// 当 requestID 为空时直接旁路返回 (nil, nil, false, nil)，保持不带 requestId 客户端的原有行为。
// 若同 (terminalID, requestID) 在 TTL 内已成功提交，直接返回 (nil, cached, true, nil)；
// 若同请求正在执行中，则等待其完成并在其成功提交时复用结果，避免并发重发导致重复注入 PTY。
func (d *SendDeduper) Begin(ctx context.Context, terminalID, requestID string) (claim *SendDedupClaim, cached any, hit bool, err error) {
	if requestID == "" {
		return nil, nil, false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		d.mu.Lock()
		now := d.now()
		b := d.buckets[terminalID]
		if b != nil {
			d.pruneBucketLocked(b, now)
			if e, ok := b.entries[requestID]; ok {
				b.lastUsed = now
				d.mu.Unlock()
				return nil, e.value, true, nil
			}
			if fl, ok := b.inflight[requestID]; ok {
				b.lastUsed = now
				d.mu.Unlock()
				select {
				case <-fl.done:
					if fl.committed {
						return nil, fl.value, true, nil
					}
					// 首个请求失败释放，允许当前请求接手重试。
					continue
				case <-ctx.Done():
					return nil, nil, false, ctx.Err()
				}
			}
		} else {
			if d.buckets == nil {
				d.buckets = map[string]*sendDedupBucket{}
			}
			d.evictTerminalBucketsLocked(now)
			b = &sendDedupBucket{
				entries:  map[string]sendDedupEntry{},
				inflight: map[string]*sendDedupFlight{},
			}
			d.buckets[terminalID] = b
		}
		fl := &sendDedupFlight{done: make(chan struct{})}
		b.inflight[requestID] = fl
		b.lastUsed = now
		d.mu.Unlock()
		return &SendDedupClaim{
			d:          d,
			terminalID: terminalID,
			key:        requestID,
			flight:     fl,
		}, nil, false, nil
	}
}

// Commit 将本次发送结果记入短期去重缓存，并唤醒所有并发等待同一 requestId 的请求。
func (c *SendDedupClaim) Commit(value any) {
	if c == nil {
		return
	}
	c.once.Do(func() {
		d := c.d
		d.mu.Lock()
		now := d.now()
		c.flight.value = value
		c.flight.committed = true
		if b := d.buckets[c.terminalID]; b != nil {
			if b.inflight[c.key] == c.flight {
				delete(b.inflight, c.key)
			}
			d.pruneBucketLocked(b, now)
			if _, exists := b.entries[c.key]; !exists {
				b.order = append(b.order, c.key)
			}
			b.entries[c.key] = sendDedupEntry{
				key:       c.key,
				value:     value,
				expiresAt: now.Add(d.effectiveTTL()),
			}
			b.lastUsed = now
			limit := d.effectiveMaxPerTerminal()
			for len(b.entries) > limit && len(b.order) > 0 {
				oldest := b.order[0]
				b.order = b.order[1:]
				delete(b.entries, oldest)
			}
		}
		close(c.flight.done)
		d.mu.Unlock()
	})
}

// Abort 在发送未成功提交时释放执行权，不污染缓存，供后续重试重新执行。
func (c *SendDedupClaim) Abort() {
	if c == nil {
		return
	}
	c.once.Do(func() {
		d := c.d
		d.mu.Lock()
		if b := d.buckets[c.terminalID]; b != nil {
			if b.inflight[c.key] == c.flight {
				delete(b.inflight, c.key)
			}
			if len(b.entries) == 0 && len(b.inflight) == 0 {
				delete(d.buckets, c.terminalID)
			}
		}
		close(c.flight.done)
		d.mu.Unlock()
	})
}

// DropTerminal 清除指定终端的全部已完成去重缓存（终端关闭时调用以释放内存）。
func (d *SendDeduper) DropTerminal(terminalID string) {
	if terminalID == "" {
		return
	}
	d.mu.Lock()
	if b := d.buckets[terminalID]; b != nil {
		clear(b.entries)
		b.order = nil
		if len(b.inflight) == 0 {
			delete(d.buckets, terminalID)
		}
	}
	d.mu.Unlock()
}

func (d *SendDeduper) pruneBucketLocked(b *sendDedupBucket, now time.Time) {
	if len(b.entries) == 0 {
		b.order = nil
		return
	}
	kept := b.order[:0]
	for _, k := range b.order {
		e, ok := b.entries[k]
		if !ok {
			continue
		}
		if !e.expiresAt.After(now) {
			delete(b.entries, k)
			continue
		}
		kept = append(kept, k)
	}
	b.order = kept
}

func (d *SendDeduper) evictTerminalBucketsLocked(now time.Time) {
	limit := d.effectiveMaxTerminals()
	if len(d.buckets) < limit {
		return
	}
	// 先清理已过期的空桶
	for id, b := range d.buckets {
		d.pruneBucketLocked(b, now)
		if len(b.entries) == 0 && len(b.inflight) == 0 {
			delete(d.buckets, id)
		}
	}
	// 仍超限时淘汰最久未活跃且无在途请求的终端桶
	for len(d.buckets) >= limit {
		var victim string
		var oldest time.Time
		for id, b := range d.buckets {
			if len(b.inflight) > 0 {
				continue
			}
			if victim == "" || b.lastUsed.Before(oldest) {
				victim = id
				oldest = b.lastUsed
			}
		}
		if victim == "" {
			return
		}
		delete(d.buckets, victim)
	}
}
