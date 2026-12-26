package daemon

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"posse/internal/rpc"
)

const desktopLease = 15 * time.Second

type desktopControl struct {
	mu                  sync.Mutex
	owner, label        string
	epoch               uint64
	nextEpoch           uint64
	expires             time.Time
	timer               *time.Timer
	changed             chan struct{}
	active              int
	blocked             bool
	closed              bool
	workspaceOperations map[*workspaceOperation]struct{}
	operations          map[rpc.DesktopOperationRef]*desktopOperation
	operationBytes      int
	saveInputBytes      int
	sequences           desktopSequences
	// 控制转移时同步关闭应答订阅，让内核及时接回应答权。
	writers map[*desktopWriter]struct{}
	// 多桌面并发会话表（键为 ClientID）：各自独立租期、序号窗口与终端连接，互不抢占。
	concurrent map[string]*desktopSession
}

type desktopSession struct {
	clientID  string
	label     string
	epoch     uint64
	expires   time.Time
	timer     *time.Timer
	changed   chan struct{}
	sequences desktopSequences
	writers   map[*desktopWriter]struct{}
}

type desktopWriter struct{ close func() }

func (c *desktopControl) initLocked() {
	if c.changed == nil {
		c.changed = make(chan struct{})
		c.epoch = 1
		c.nextEpoch = 1
	}
	if c.nextEpoch < c.epoch {
		c.nextEpoch = c.epoch
	}
}

func (c *desktopControl) allocEpochLocked() uint64 {
	c.initLocked()
	c.nextEpoch++
	return c.nextEpoch
}

func (c *desktopControl) revokeLocked() {
	c.initLocked()
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	for w := range c.writers {
		w.close()
		delete(c.writers, w)
	}
	c.owner, c.label = "", ""
	c.expires = time.Time{}
	c.epoch++
	if c.nextEpoch < c.epoch {
		c.nextEpoch = c.epoch
	}
	c.sequences = desktopSequences{}
	close(c.changed)
	c.changed = make(chan struct{})
}

func (c *desktopControl) revokeConcurrentLocked(clientID string) {
	sess := c.concurrent[clientID]
	if sess == nil {
		return
	}
	if sess.timer != nil {
		sess.timer.Stop()
		sess.timer = nil
	}
	for w := range sess.writers {
		w.close()
		delete(sess.writers, w)
	}
	delete(c.concurrent, clientID)
	close(sess.changed)
}

func (c *desktopControl) expireLocked() {
	c.initLocked()
	now := time.Now()
	if c.owner != "" && !now.Before(c.expires) {
		c.revokeLocked()
	}
	for id, sess := range c.concurrent {
		if !now.Before(sess.expires) {
			c.revokeConcurrentLocked(id)
		}
	}
}

func (c *desktopControl) renewLocked() {
	c.expires = time.Now().Add(desktopLease)
	if c.timer != nil {
		c.timer.Stop()
	}
	c.timer = time.AfterFunc(desktopLease, func() { c.mu.Lock(); defer c.mu.Unlock(); c.expireLocked() })
}

func (c *desktopControl) renewConcurrentLocked(sess *desktopSession) {
	sess.expires = time.Now().Add(desktopLease)
	if sess.timer != nil {
		sess.timer.Stop()
	}
	sess.timer = time.AfterFunc(desktopLease, func() { c.mu.Lock(); defer c.mu.Unlock(); c.expireLocked() })
}

func (d *Daemon) desktopStateLocked() rpc.DesktopState {
	c := &d.desktop
	st := rpc.DesktopState{InstanceID: d.instanceID, Epoch: c.epoch, Owner: c.owner, Label: c.label, Concurrent: true}
	if !c.expires.IsZero() {
		st.ExpiresAt = c.expires.UnixMilli()
	}
	return st
}

func (d *Daemon) desktopConcurrentStateLocked(sess *desktopSession) rpc.DesktopState {
	st := rpc.DesktopState{
		InstanceID: d.instanceID,
		Epoch:      sess.epoch,
		Owner:      sess.clientID,
		Label:      sess.label,
		Concurrent: true,
	}
	if !sess.expires.IsZero() {
		st.ExpiresAt = sess.expires.UnixMilli()
	}
	return st
}

func (d *Daemon) desktopStatus(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ClientID string `json:"clientId,omitempty"`
	}
	if len(raw) > 0 && string(raw) != "null" {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	c := &d.desktop
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expireLocked()
	if p.ClientID != "" {
		if sess := c.concurrent[p.ClientID]; sess != nil {
			return d.desktopConcurrentStateLocked(sess), nil
		}
	}
	return d.desktopStateLocked(), nil
}

func (d *Daemon) desktopTake(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "desktop.take"); err != nil {
		return nil, err
	}
	var p rpc.DesktopRequest
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if p.ClientID == "" || len(p.ClientID) > 128 || len(p.Label) > 128 {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid desktop identity")
	}
	c := &d.desktop
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expireLocked()
	if c.blocked {
		return nil, rpc.Errorf(rpc.CodeBusy, "desktop control is unavailable during handoff")
	}
	if p.InstanceID != d.instanceID {
		return nil, rpc.Errorf(rpc.CodeConflict, "desktop control changed; refresh before taking control")
	}
	if p.Concurrent {
		// 多桌面并发会话：只为当前 ClientID 分配独立代次和租约，不抢占也不踢掉其他桌面端。
		// 若此前存在无身份旧窗口（c.owner == "" 且挂在 c.writers 中），首次并发接入时关闭它们避免双应答。
		if c.owner == "" && len(c.writers) > 0 {
			c.revokeLocked()
		}
		if c.concurrent == nil {
			c.concurrent = map[string]*desktopSession{}
		}
		if c.concurrent[p.ClientID] != nil {
			c.revokeConcurrentLocked(p.ClientID)
		}
		sess := &desktopSession{
			clientID: p.ClientID,
			label:    p.Label,
			epoch:    c.allocEpochLocked(),
			changed:  make(chan struct{}),
		}
		c.concurrent[p.ClientID] = sess
		c.renewConcurrentLocked(sess)
		return d.desktopConcurrentStateLocked(sess), nil
	}
	if p.Epoch != c.epoch {
		return nil, rpc.Errorf(rpc.CodeConflict, "desktop control changed; refresh before taking control")
	}
	if p.Automatic && ((c.owner != "" && c.owner != p.ClientID) || len(c.concurrent) > 0) {
		return d.desktopStateLocked(), nil
	}
	// 每次明确接管都换代，旧确认回调及旧连接不能沿用控制资格。
	c.revokeLocked()
	c.owner, c.label = p.ClientID, p.Label
	c.renewLocked()
	return d.desktopStateLocked(), nil
}

func (d *Daemon) desktopSessionLocked(id *rpc.DesktopIdentity) (legacy bool, sess *desktopSession) {
	if id == nil || id.ClientID == "" || id.InstanceID != d.instanceID {
		return false, nil
	}
	c := &d.desktop
	if id.ClientID == c.owner && id.Epoch == c.epoch {
		return true, nil
	}
	if s := c.concurrent[id.ClientID]; s != nil && id.Epoch == s.epoch {
		return false, s
	}
	return false, nil
}

func (d *Daemon) desktopValidLocked(id *rpc.DesktopIdentity) bool {
	legacy, sess := d.desktopSessionLocked(id)
	return legacy || sess != nil
}

func (d *Daemon) desktopLabelLocked(id *rpc.DesktopIdentity) string {
	legacy, sess := d.desktopSessionLocked(id)
	if legacy {
		return d.desktop.label
	}
	if sess != nil {
		return sess.label
	}
	return ""
}

func (d *Daemon) desktopHeartbeat(_ context.Context, raw json.RawMessage) (any, error) {
	var id rpc.DesktopIdentity
	if err := rpc.Decode(raw, &id); err != nil {
		return nil, err
	}
	c := &d.desktop
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expireLocked()
	legacy, sess := d.desktopSessionLocked(&id)
	if !legacy && sess == nil {
		return nil, rpc.Errorf(rpc.CodeReadOnly, "desktop control is no longer held")
	}
	if sess != nil {
		c.renewConcurrentLocked(sess)
		return d.desktopConcurrentStateLocked(sess), nil
	}
	c.renewLocked()
	return d.desktopStateLocked(), nil
}

func (d *Daemon) desktopRelease(_ context.Context, raw json.RawMessage) (any, error) {
	var id rpc.DesktopIdentity
	if err := rpc.Decode(raw, &id); err != nil {
		return nil, err
	}
	c := &d.desktop
	c.mu.Lock()
	c.expireLocked()
	legacy, sess := d.desktopSessionLocked(&id)
	if !legacy && sess == nil {
		c.mu.Unlock()
		return nil, rpc.Errorf(rpc.CodeReadOnly, "desktop control is no longer held")
	}
	var st rpc.DesktopState
	if sess != nil {
		c.revokeConcurrentLocked(sess.clientID)
		st = d.desktopStateLocked()
	} else {
		c.revokeLocked()
		st = d.desktopStateLocked()
	}
	c.mu.Unlock()
	d.window.forgetClient(id.ClientID)
	d.inlineImages.forgetClient(id.ClientID)
	return st, nil
}

// desktopInput 把输入接受与接管放在同一个边界；无身份的旧版接入只在没有任何控制端时允许。
func (d *Daemon) desktopInput(id *rpc.DesktopIdentity, legacyEpoch uint64, fn func()) bool {
	c := &d.desktop
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expireLocked()
	valid := d.desktopValidLocked(id)
	if id == nil {
		valid = c.owner == "" && len(c.concurrent) == 0 && c.epoch == legacyEpoch
	}
	if !valid {
		return false
	}
	if fn != nil {
		fn()
	}
	return true
}

// beginDesktopRestore 只登记接受，恢复期间允许另一端接管，但升级须等恢复结束。
func (d *Daemon) beginDesktopRestore(id *rpc.DesktopIdentity) (func(), error) {
	c := &d.desktop
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expireLocked()
	if id == nil && (c.owner != "" || len(c.concurrent) > 0) || id != nil && !d.desktopValidLocked(id) {
		return nil, rpc.Errorf(rpc.CodeReadOnly, "take desktop control before restoring a terminal")
	}
	if c.blocked {
		return nil, rpc.Errorf(rpc.CodeBusy, "workspace writes are blocked during handoff")
	}
	c.active++
	return func() { c.mu.Lock(); c.active--; c.mu.Unlock() }, nil
}

func (c *desktopControl) blockHandoff() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active != 0 || c.blocked {
		return rpc.Errorf(rpc.CodeBusy, "workspace operations are still running; retry after they finish")
	}
	c.blocked = true
	return nil
}

func (c *desktopControl) unblock() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.blocked = false
	}
}

func (c *desktopControl) shutdown() {
	c.mu.Lock()
	c.blocked, c.closed = true, true
	c.revokeLocked()
	for id := range c.concurrent {
		c.revokeConcurrentLocked(id)
	}
	var pending []<-chan struct{}
	for op := range c.workspaceOperations {
		op.cancel()
		pending = append(pending, op.done)
	}
	for _, op := range c.operations {
		if op.value.FinishedAt == 0 {
			op.cancel()
			pending = append(pending, op.done)
		}
	}
	c.mu.Unlock()
	// 存储与终端在调用方随后关闭，必须先收拢已接受的工作区修改。
	for _, done := range pending {
		<-done
	}
}

func (d *Daemon) registerDesktop(srv *rpc.Server) {
	srv.Handle("desktop.status", d.desktopStatus)
	srv.Handle("desktop.take", d.desktopTake)
	srv.Handle("desktop.heartbeat", d.desktopHeartbeat)
	srv.Handle("desktop.release", d.desktopRelease)
	srv.Handle("desktop.call", func(ctx context.Context, raw json.RawMessage) (any, error) {
		return d.desktopCall(srv, ctx, raw)
	})
	srv.Handle("desktop.operation", d.desktopOperationStatus)
	srv.Handle("desktop.operation.cancel", d.desktopOperationCancel)
	srv.Handle("desktop.operations", d.desktopOperations)
}
