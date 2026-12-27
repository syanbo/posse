package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"time"

	"posse/internal/rpc"
)

const (
	eventRingCap         = 512
	eventSubBuf          = 64
	eventHeartbeatPeriod = 25 * time.Second
)

// Event 是 events.subscribe 下发的一条轻量事件帧（仅带资源引用与版本号，不含重载荷）。
type Event struct {
	Seq        uint64 `json:"seq"`
	Topic      string `json:"topic"`                // terminal | discussion | task | permission | schedule | lark | plugin | snippets | system
	Kind       string `json:"kind"`                 // updated | resync | heartbeat
	ResourceID string `json:"resourceId,omitempty"` // 相关资源 ID（可选）
	Rev        int64  `json:"rev,omitempty"`
	At         int64  `json:"at"` // Unix 毫秒
}

type eventSubscriber struct {
	ch         chan Event
	topics     map[string]bool // 空表示订阅全部允许的主题
	resourceID string
	readOnly   bool
	mu         sync.Mutex
	needResync bool
}

func (s *eventSubscriber) matches(ev Event) bool {
	if s.readOnly && ev.Topic == "lark" {
		return false
	}
	if len(s.topics) > 0 && !s.topics[ev.Topic] {
		return false
	}
	if s.resourceID != "" && ev.ResourceID != "" && ev.ResourceID != s.resourceID {
		return false
	}
	if s.resourceID != "" && ev.ResourceID == "" {
		return false
	}
	return true
}

// eventBus 为 events.subscribe 维护单调序号、有界环形历史与订阅者分发，慢消费者自动降级为 resync 提示。
type eventBus struct {
	mu              sync.Mutex
	seq             uint64
	ring            []Event
	subs            map[*eventSubscriber]struct{}
	heartbeatPeriod time.Duration // 0 时使用 eventHeartbeatPeriod；单测可调小
}

func (b *eventBus) publish(topic, kind, resourceID string, rev int64) Event {
	b.mu.Lock()
	b.seq++
	ev := Event{
		Seq:        b.seq,
		Topic:      topic,
		Kind:       kind,
		ResourceID: resourceID,
		Rev:        rev,
		At:         time.Now().UnixMilli(),
	}
	if len(b.ring) < eventRingCap {
		b.ring = append(b.ring, ev)
	} else {
		copy(b.ring, b.ring[1:])
		b.ring[len(b.ring)-1] = ev
	}
	subs := make([]*eventSubscriber, 0, len(b.subs))
	for sub := range b.subs {
		subs = append(subs, sub)
	}
	b.mu.Unlock()

	for _, sub := range subs {
		if !sub.matches(ev) {
			continue
		}
		sub.mu.Lock()
		if sub.needResync {
			sub.mu.Unlock()
			continue
		}
		select {
		case sub.ch <- ev:
		default:
			sub.needResync = true
		}
		sub.mu.Unlock()
	}
	return ev
}

// subscribe 原子登记订阅者并按 since 返回需要补发的环形历史（或 resync 标记）。
func (b *eventBus) subscribe(sub *eventSubscriber, since uint64) (replay []Event, resync bool, currentSeq uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.subs == nil {
		b.subs = map[*eventSubscriber]struct{}{}
	}
	b.subs[sub] = struct{}{}
	currentSeq = b.seq
	if since == 0 {
		return nil, false, currentSeq
	}
	if since > b.seq {
		return nil, true, currentSeq
	}
	if len(b.ring) == 0 {
		return nil, since < b.seq, currentSeq
	}
	oldest := b.ring[0].Seq
	if since+1 < oldest {
		return nil, true, currentSeq
	}
	for _, ev := range b.ring {
		if ev.Seq > since && sub.matches(ev) {
			replay = append(replay, ev)
		}
	}
	return replay, false, currentSeq
}

func (b *eventBus) unsubscribe(sub *eventSubscriber) {
	b.mu.Lock()
	delete(b.subs, sub)
	b.mu.Unlock()
}

func (d *Daemon) emitEvent(topic, kind, resourceID string, rev int64) {
	d.events.publish(topic, kind, resourceID, rev)
}

var validEventTopics = map[string]bool{
	"terminal":   true,
	"discussion": true,
	"task":       true,
	"permission": true,
	"schedule":   true,
	"lark":       true,
	"plugin":     true,
	"snippets":   true,
	"system":     true,
}

type eventsSubscribeParams struct {
	Topics     []string `json:"topics,omitempty"`
	ResourceID string   `json:"resourceId,omitempty"`
	Since      uint64   `json:"since,omitempty"`
	Caller     string   `json:"caller,omitempty"`
}

// eventsSubscribe 提供 NDJSON 实时事件流：支持主题/资源过滤、since 断点续传、慢消费 resync 与心跳帧。
func (d *Daemon) eventsSubscribe(ctx context.Context, raw json.RawMessage, conn net.Conn, _ *bufio.Reader) error {
	var p eventsSubscribeParams
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return rpc.Errorf(rpc.CodeBadRequest, "invalid events.subscribe params")
		}
	}
	callerInfo, _ := d.resolveRoleCaller(ctx, p.Caller)
	topicSet := map[string]bool{}
	for _, t := range p.Topics {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" {
			continue
		}
		if !validEventTopics[t] {
			return rpc.Errorf(rpc.CodeBadRequest, "unknown event topic %q", t)
		}
		if callerInfo.IsReadOnly && t == "lark" {
			return rpc.Errorf(rpc.CodePermissionDenied, "read-only session cannot subscribe to topic %q", t)
		}
		topicSet[t] = true
	}

	sub := &eventSubscriber{
		ch:         make(chan Event, eventSubBuf),
		topics:     topicSet,
		resourceID: strings.TrimSpace(p.ResourceID),
		readOnly:   callerInfo.IsReadOnly,
	}
	replay, needResync, curSeq := d.events.subscribe(sub, p.Since)
	defer d.events.unsubscribe(sub)

	rpc.WriteResult(conn, map[string]any{
		"subscribed": true,
		"seq":        curSeq,
		"resync":     needResync,
	})
	_ = conn.SetWriteDeadline(time.Time{})

	enc := json.NewEncoder(conn)
	if needResync {
		if err := enc.Encode(Event{Seq: curSeq, Topic: "system", Kind: "resync", At: time.Now().UnixMilli()}); err != nil {
			return nil
		}
	} else {
		for _, ev := range replay {
			if err := enc.Encode(ev); err != nil {
				return nil
			}
		}
	}

	// 监控对端断开
	peerClosed := make(chan struct{})
	go func() {
		defer close(peerClosed)
		buf := make([]byte, 16)
		for {
			if _, err := conn.Read(buf); err != nil {
				return
			}
		}
	}()

	hbPeriod := d.events.heartbeatPeriod
	if hbPeriod <= 0 {
		hbPeriod = eventHeartbeatPeriod
	}
	hb := time.NewTicker(hbPeriod)
	defer hb.Stop()
	exiting := d.exitDone()

	for {
		sub.mu.Lock()
		dropped := sub.needResync
		if dropped {
			sub.needResync = false
		}
		sub.mu.Unlock()
		if dropped {
			d.events.mu.Lock()
			latest := d.events.seq
			d.events.mu.Unlock()
			if err := enc.Encode(Event{Seq: latest, Topic: "system", Kind: "resync", At: time.Now().UnixMilli()}); err != nil {
				return nil
			}
		}

		select {
		case <-ctx.Done():
			return nil
		case <-exiting:
			return nil
		case <-peerClosed:
			return nil
		case ev := <-sub.ch:
			if err := enc.Encode(ev); err != nil {
				return nil
			}
		case <-hb.C:
			d.events.mu.Lock()
			latest := d.events.seq
			d.events.mu.Unlock()
			if err := enc.Encode(Event{Seq: latest, Topic: "system", Kind: "heartbeat", At: time.Now().UnixMilli()}); err != nil {
				return nil
			}
		}
	}
}
