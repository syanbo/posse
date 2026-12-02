package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"posse/internal/client"
	"posse/internal/errtext"
	"posse/internal/plugin"
)

type pluginThemeOption struct {
	ID         string
	PluginID   string
	Name       string
	NameZh     string
	Appearance string
	Resolved   plugin.ResolvedTheme
}

type pluginHostState struct {
	loaded    bool
	busyID    string
	err       string
	notice    string
	plugins   []plugin.Installed
	statuses  map[string]plugin.RuntimeStatus
	scripts   []plugin.Script
	lightList []pluginThemeOption
	darkList  []pluginThemeOption
	approvals []plugin.ApprovalRequest
	subCancel context.CancelFunc
}

func (a *app) pluginHost() *pluginHostState {
	return &a.windowOwner().plugins
}

// loadPluginsAndThemes 从本机 $POSSE_HOME/plugins 与 scripts 加载插件目录与 L0 主题并立即生效。
func (a *app) loadPluginsAndThemes() {
	owner := a.windowOwner()
	ph := &owner.plugins
	reg, err := plugin.NewRegistry(owner.home)
	if err != nil {
		ph.err = errtext.Text(err)
	}
	if reg != nil {
		ph.plugins = reg.List()
	} else {
		ph.plugins = nil
	}
	scripts, _ := plugin.DiscoverScripts(owner.home)
	ph.scripts = scripts

	var lights, darks []pluginThemeOption
	for _, p := range ph.plugins {
		if !p.Active() {
			continue
		}
		for _, tc := range p.Manifest.Contributes.Themes {
			res, _, err := plugin.LoadThemeContribution(p.Dir, tc)
			if err != nil {
				continue
			}
			res.PluginID = p.Manifest.ID
			opt := pluginThemeOption{
				ID:         res.ID,
				PluginID:   p.Manifest.ID,
				Name:       res.Name,
				NameZh:     res.NameZh,
				Appearance: tc.Appearance,
				Resolved:   res,
			}
			if tc.Appearance == "dark" {
				darks = append(darks, opt)
			} else {
				lights = append(lights, opt)
			}
		}
	}
	ph.lightList = lights
	ph.darkList = darks
	ph.loaded = true
	owner.applyActiveThemes()
}

// applyActiveThemes 根据 ui.json 的 themeLight/themeDark 原子更新全局主题快照，
// 并刷新所有已打开的终端视图（SetTheme），确保热切换立即覆盖全部界面与终端。
func (a *app) applyActiveThemes() {
	owner := a.windowOwner()
	ph := &owner.plugins
	var lightTheme, darkTheme *plugin.ResolvedTheme
	if owner.state.ThemeLight != "" {
		for i := range ph.lightList {
			if ph.lightList[i].ID == owner.state.ThemeLight {
				cp := ph.lightList[i].Resolved
				lightTheme = &cp
				break
			}
		}
	}
	if owner.state.ThemeDark != "" {
		for i := range ph.darkList {
			if ph.darkList[i].ID == owner.state.ThemeDark {
				cp := ph.darkList[i].Resolved
				darkTheme = &cp
				break
			}
		}
	}
	set := applyPluginThemeSet(lightTheme, darkTheme)
	owner.syncTerminalThemes(set.termLight, set.termDark)
}

func (a *app) syncTerminalThemes(light, dark interface{}) {
	// 同时遍历主窗口及所有已挂载主机视图中的活跃终端标签
	applyOne := func(v *app) {
		if v == nil {
			return
		}
		for _, pane := range v.panes {
			if pane != nil && pane.term != nil {
				lt, dt := terminalThemes()
				pane.term.SetTheme(lt, dt)
			}
		}
		if v.skillRun.term != nil {
			lt, dt := terminalThemes()
			v.skillRun.term.SetTheme(lt, dt)
		}
	}
	owner := a.windowOwner()
	applyOne(owner)
	if owner.views != nil {
		for _, h := range owner.views.all {
			if h != owner {
				applyOne(h)
			}
		}
	}
	if owner.win != nil {
		owner.win.Invalidate()
	}
}

// refreshPluginStatuses 异步向本机 possed 拉取运行中插件的实时 PID、内存与待审批列表。
func (a *app) refreshPluginStatuses() {
	owner := a.windowOwner()
	if owner.c == nil || owner.c.Remote {
		return
	}
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var listRes struct {
			Plugins []struct {
				ID     string               `json:"id"`
				Status plugin.RuntimeStatus `json:"status"`
			} `json:"plugins"`
		}
		if err := c.Call(ctx, "plugin.list", nil, &listRes); err != nil {
			return
		}
		var apprRes struct {
			Pending []plugin.ApprovalRequest `json:"pending"`
		}
		_ = c.Call(ctx, "plugin.approvals", nil, &apprRes)

		stMap := make(map[string]plugin.RuntimeStatus, len(listRes.Plugins))
		for _, it := range listRes.Plugins {
			stMap[it.ID] = it.Status
		}
		owner.runOnMain(func() {
			owner.plugins.statuses = stMap
			owner.plugins.approvals = apprRes.Pending
		})
	}()
}

// startPluginSubscription 建立到本机 possed 的 plugin.subscribe 长连接，接收插件热重载与审批通知。
func (a *app) startPluginSubscription() {
	owner := a.windowOwner()
	if owner.c == nil || owner.c.Remote {
		return
	}
	ph := &owner.plugins
	if ph.subCancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	ph.subCancel = cancel
	go func() {
		backoff := 500 * time.Millisecond
		for ctx.Err() == nil {
			c := owner.baseClient()
			var ack struct {
				Subscribed bool `json:"subscribed"`
			}
			conn, r, err := c.Open(ctx, "plugin.subscribe", nil, &ack)
			if err != nil {
				select {
				case <-ctx.Done():
					return
				case <-time.After(backoff):
					backoff = min(backoff*2, 5*time.Second)
					continue
				}
			}
			backoff = 500 * time.Millisecond
			owner.readPluginEvents(ctx, conn, r)
			_ = conn.Close()
		}
	}()
}

func (a *app) stopPluginSubscription() {
	owner := a.windowOwner()
	if owner.plugins.subCancel != nil {
		owner.plugins.subCancel()
		owner.plugins.subCancel = nil
	}
}

func (a *app) readPluginEvents(ctx context.Context, conn interface{ Close() error }, r *bufio.Reader) {
	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var ev struct {
			PluginID string          `json:"pluginId"`
			Event    string          `json:"event"`
			Params   json.RawMessage `json:"params"`
		}
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		switch ev.Event {
		case "plugin.reloaded", "plugin.stateChanged", "plugin.configChanged":
			a.runOnMain(func() {
				a.loadPluginsAndThemes()
				a.refreshPluginStatuses()
				a.refreshPluginDevices()
			})
		case "device.changed":
			a.runOnMain(func() {
				a.refreshPluginDevices()
			})
		case "surface.frame":
			var sig plugin.FrameSignal
			if json.Unmarshal(ev.Params, &sig) == nil && sig.SessionID != "" {
				a.onPluginSurfaceFrame(sig)
			}
		case "approval.request":
			var req plugin.ApprovalRequest
			if json.Unmarshal(ev.Params, &req) == nil && req.ID != "" {
				a.runOnMain(func() {
					a.plugins.approvals = append(a.plugins.approvals, req)
				})
			}
		}
	}
}

func (a *app) baseClient() *clientRef {
	owner := a.windowOwner()
	return &clientRef{a: owner}
}

type clientRef struct{ a *app }

func (cr *clientRef) rawClient() *client.Client {
	req := cr.a.request()
	if req.client != nil {
		return req.client
	}
	return cr.a.c
}

func (cr *clientRef) Call(ctx context.Context, method string, params, out any) error {
	c := cr.rawClient()
	if c == nil {
		return errors.New("daemon is still starting; try again in a moment")
	}
	return c.Call(ctx, method, params, out)
}

func (cr *clientRef) Open(ctx context.Context, method string, params, out any) (net.Conn, *bufio.Reader, error) {
	c := cr.rawClient()
	if c == nil {
		return nil, nil, errors.New("daemon is still starting; try again in a moment")
	}
	return c.Open(ctx, method, params, out)
}

func (a *app) hasDeviceProviderPlugin() bool {
	owner := a.windowOwner()
	for _, p := range owner.plugins.plugins {
		if p.Active() && p.Manifest.Contributes.DeviceProvider != nil {
			return true
		}
	}
	return false
}

func (a *app) runOnMain(fn func()) {
	owner := a.windowOwner()
	if owner.mainUpdate != nil {
		owner.mainUpdate(fn)
		return
	}
	if owner.win != nil {
		owner.win.Update(fn)
		return
	}
	fn()
}

func (a *app) installOfficialPlugin(entry plugin.OfficialEntry) {
	owner := a.windowOwner()
	ph := &owner.plugins
	if ph.busyID != "" {
		return
	}
	ph.busyID = entry.ID
	ph.err = ""
	ph.notice = ""
	home := owner.home
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		reg, err := plugin.NewRegistry(home)
		var inst plugin.Installed
		if err == nil {
			inst, err = plugin.InstallOfficial(ctx, reg, entry, "", nil, func(id string) error {
				_ = c.Call(ctx, "plugin.stop", map[string]string{"id": id}, nil)
				return nil
			})
		}
		if err == nil && len(inst.Manifest.Contributes.Skills) > 0 {
			_ = plugin.SyncPluginSkills("", inst)
		}
		if err == nil {
			_ = c.Call(ctx, "plugin.reload", map[string]string{"id": entry.ID}, nil)
		}
		owner.runOnMain(func() {
			owner.plugins.busyID = ""
			if err != nil {
				owner.plugins.err = errtext.Text(err)
			} else {
				owner.loadPluginsAndThemes()
				owner.refreshPluginStatuses()
			}
		})
	}()
}

func (a *app) setPluginEnabled(id string, enabled bool) {
	owner := a.windowOwner()
	ph := &owner.plugins
	if ph.busyID != "" {
		return
	}
	ph.busyID = id
	ph.err = ""
	c := owner.baseClient()
	method := "plugin.disable"
	if enabled {
		method = "plugin.enable"
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := c.Call(ctx, method, map[string]string{"id": id}, nil)
		owner.runOnMain(func() {
			owner.plugins.busyID = ""
			if err != nil {
				owner.plugins.err = errtext.Text(err)
			}
			owner.loadPluginsAndThemes()
			owner.refreshPluginStatuses()
		})
	}()
}

func (a *app) stopPluginProcess(id string) {
	owner := a.windowOwner()
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = c.Call(ctx, "plugin.stop", map[string]string{"id": id}, nil)
		owner.runOnMain(func() { owner.refreshPluginStatuses() })
	}()
}

func (a *app) removePluginByID(id string) {
	owner := a.windowOwner()
	ph := &owner.plugins
	if ph.busyID != "" {
		return
	}
	ph.busyID = id
	ph.err = ""
	home := owner.home
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = c.Call(ctx, "plugin.stop", map[string]string{"id": id}, nil)
		reg, err := plugin.NewRegistry(home)
		if err == nil {
			if inst, ok := reg.Get(id); ok {
				if len(inst.Manifest.Contributes.Skills) > 0 {
					_ = plugin.RemovePluginSkills("", inst)
				}
				err = os.RemoveAll(inst.Dir)
				if err == nil {
					err = reg.RemoveEntry(id)
				}
			}
		}
		_ = c.Call(ctx, "plugin.reload", map[string]string{"id": id}, nil)
		owner.runOnMain(func() {
			owner.plugins.busyID = ""
			if err != nil {
				owner.plugins.err = errtext.Text(err)
			}
			owner.loadPluginsAndThemes()
			owner.refreshPluginStatuses()
		})
	}()
}

func (a *app) runUserScript(sc plugin.Script) {
	owner := a.windowOwner()
	home := owner.home
	sock := owner.c.Socket
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		var outBuf strings.Builder
		err := plugin.RunScript(ctx, sc, plugin.ScriptRunOptions{
			Home:       home,
			Socket:     sock,
			UseLoginSh: true,
			Stdout:     &outBuf,
			Stderr:     &outBuf,
		})
		owner.runOnMain(func() {
			if err != nil {
				owner.plugins.err = errtext.Text(err)
			} else if msg := strings.TrimSpace(outBuf.String()); msg != "" {
				owner.plugins.notice = msg
			}
		})
	}()
}

func (a *app) decidePluginApproval(id string, dec plugin.ApprovalDecision) {
	owner := a.windowOwner()
	owner.plugins.approvals = slices.DeleteFunc(owner.plugins.approvals, func(r plugin.ApprovalRequest) bool {
		return r.ID == id
	})
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = c.Call(ctx, "plugin.approve", map[string]any{"id": id, "decision": dec}, nil)
	}()
}

func (a *app) openLocalDir(dir string) {
	_ = os.MkdirAll(dir, 0o700)
	_ = mygo.Shell.OpenPath(filepath.Clean(dir))
}

func formatPluginMemory(kb uint64) string {
	if kb >= 1024 {
		return fmt.Sprintf("%.1f MB", float64(kb)/1024.0)
	}
	return fmt.Sprintf("%d KB", kb)
}

func isChineseLocale(c *ui.Context) bool {
	return strings.HasPrefix(strings.ToLower(string(errtext.Current())), "zh")
}
