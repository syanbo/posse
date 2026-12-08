// Package battery 读取宿主机电池电量与供电状态，供手机端了解电脑是否插电及剩余电量。
package battery

import (
	"context"
	"sync"
	"time"
)

const (
	defaultTTL     = 15 * time.Second
	defaultTimeout = 1500 * time.Millisecond
)

// Status 描述宿主机当前电池电量与外接电源状态；无电池主机为 nil。
type Status struct {
	Percent  int  `json:"percent"`
	Plugged  bool `json:"plugged"`
	Charging bool `json:"charging,omitempty"`
}

func cloneStatus(s *Status) *Status {
	if s == nil {
		return nil
	}
	cp := *s
	return &cp
}

// Reader 带 TTL 缓存与非阻塞后台刷新的宿主机电量读取器，避免频繁轮询阻塞 RPC。
type Reader struct {
	ttl     time.Duration
	timeout time.Duration
	probe   func(ctx context.Context) (*Status, bool)
	now     func() time.Time

	mu         sync.Mutex
	cached     *Status
	fetchedAt  time.Time
	refreshing bool
	waitCh     chan struct{}
}

// NewReader 创建按平台读取宿主机电量的缓存读取器。
func NewReader() *Reader {
	return &Reader{
		ttl:     defaultTTL,
		timeout: defaultTimeout,
		probe:   probeSystem,
		now:     time.Now,
	}
}

// Current 返回宿主机当前电量与供电状态。
// 首次调用同步探测一次（受 timeout 限制）；后续缓存过期时立即返回上次读数并异步刷新，不阻塞热路径。
func (r *Reader) Current() *Status {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	now := r.now()
	if !r.fetchedAt.IsZero() {
		if now.Sub(r.fetchedAt) < r.ttl {
			out := cloneStatus(r.cached)
			r.mu.Unlock()
			return out
		}
		out := cloneStatus(r.cached)
		if !r.refreshing {
			r.refreshing = true
			go r.refreshAsync()
		}
		r.mu.Unlock()
		return out
	}
	if r.refreshing {
		ch := r.waitCh
		r.mu.Unlock()
		if ch != nil {
			<-ch
		}
		r.mu.Lock()
		out := cloneStatus(r.cached)
		r.mu.Unlock()
		return out
	}
	r.refreshing = true
	ch := make(chan struct{})
	r.waitCh = ch
	r.mu.Unlock()

	st, ok := r.runProbe()
	r.mu.Lock()
	if ok {
		r.cached = cloneStatus(st)
	}
	r.fetchedAt = r.now()
	r.refreshing = false
	r.waitCh = nil
	close(ch)
	out := cloneStatus(r.cached)
	r.mu.Unlock()
	return out
}

func (r *Reader) refreshAsync() {
	st, ok := r.runProbe()
	r.mu.Lock()
	if ok {
		r.cached = cloneStatus(st)
	}
	r.fetchedAt = r.now()
	r.refreshing = false
	r.mu.Unlock()
}

func (r *Reader) runProbe() (*Status, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), r.timeout)
	defer cancel()
	return r.probe(ctx)
}
