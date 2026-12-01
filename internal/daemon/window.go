package daemon

import (
	"context"
	"sync"
	"time"

	"posse/internal/host"
)

// windowFresh 内没收到窗口的轮询就当窗口关了：窗口每秒调一次 daemon.status
const windowFresh = 5 * time.Second

// windowColors 是窗口报来的终端配色（daemon.status 的 colors）。窗口可以不跟系统的深浅
// （设置里选了浅色或深色），只看窗口接着哪个终端判断不了它开没开、选了哪套，所以随轮询报。
// 配色变了换到所有终端上：没接入的终端内核也照它应答，手机照它画；
// 窗口开着时新终端按它起，程序启动时查到的底色和窗口一致，窗口关了按系统外观选。
type clientColor struct {
	colors host.Colors
	at     time.Time
}

type windowColors struct {
	mu       sync.Mutex
	colors   *host.Colors
	at       time.Time
	byClient map[string]clientColor
}

// report 记下窗口的配色，返回要不要换到所有终端上：配色变了，或者之前当窗口关了
// （那期间新建的终端按系统外观起）
func (w *windowColors) report(c host.Colors) bool {
	return w.reportClient("", c)
}

// reportClient 按桌面端记录上次上报的配色：多端深浅主题不同时，不会每秒轮询互相覆盖抖动；
// 超过 windowFresh 的离线端自动淘汰，任一端主动切换主题、或回到单端/超时恢复时正常广播。
func (w *windowColors) reportClient(clientID string, c host.Colors) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	stale := now.Sub(w.at) > windowFresh
	w.at = now
	if stale {
		w.byClient = nil
	}
	if clientID != "" {
		if w.byClient == nil {
			w.byClient = map[string]clientColor{}
		}
		for id, entry := range w.byClient {
			if id != clientID && now.Sub(entry.at) > windowFresh {
				delete(w.byClient, id)
			}
		}
		prev, seen := w.byClient[clientID]
		w.byClient[clientID] = clientColor{colors: c, at: now}
		if seen && prev.colors == c && w.colors != nil && !stale {
			return false
		}
		if w.colors != nil && *w.colors == c && !stale {
			return false
		}
		// 多端并发且初次接入新端时，不覆盖已有活跃配色；只有它后续主动切主题、回到单端或已过期才切换。
		if !seen && w.colors != nil && !stale && len(w.byClient) > 1 {
			return false
		}
		w.colors = &c
		return true
	}
	if w.colors != nil && *w.colors == c && !stale {
		return false
	}
	w.colors = &c
	return true
}

func (w *windowColors) forgetClient(clientID string) {
	if clientID == "" {
		return
	}
	w.mu.Lock()
	delete(w.byClient, clientID)
	w.mu.Unlock()
}

func (w *windowColors) current() *host.Colors {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.colors == nil || time.Since(w.at) > windowFresh {
		return nil
	}
	c := *w.colors
	return &c
}

func (d *Daemon) desktopWindowReported(ctx context.Context, colors host.Colors) {
	c := &d.desktop
	c.mu.Lock()
	c.expireLocked()
	p, desktop := ctx.Value(desktopCallContext{}).(desktopRequestContext)
	if c.blocked || desktop && !d.desktopValidLocked(&p.identity) || !desktop && (c.owner != "" || len(c.concurrent) > 0) {
		c.mu.Unlock()
		return
	}
	clientID := ""
	if desktop {
		clientID = p.identity.ClientID
	}
	c.mu.Unlock()
	d.windowReportedClient(clientID, colors)
}

// windowReported 处理窗口随 daemon.status 报来的配色。
func (d *Daemon) windowReported(c host.Colors) {
	d.windowReportedClient("", c)
}

func (d *Daemon) windowReportedClient(clientID string, c host.Colors) {
	if !d.window.reportClient(clientID, c) {
		return
	}
	d.mu.Lock()
	terms := make([]*session, 0, len(d.terms))
	for _, s := range d.terms {
		terms = append(terms, s)
	}
	d.mu.Unlock()
	for _, s := range terms {
		s.SetColors(c)
	}
}
