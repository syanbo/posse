package app

import (
	"context"
	"errors"
	"net/url"
	"os/exec"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/rpc"
	"posse/internal/tslink"
	"posse/locales"
)

// tailscaleView 是手机页「内置 Tailscale」卡片的状态：
// 独立管理开关、登录链接、高级设置（节点名、ControlURL、一次性 AuthKey、代理兼容开关）和重置身份。
type tailscaleView struct {
	st       tslink.Status
	loaded   bool
	loading  bool
	loadedAt time.Time
	old      bool   // 常驻进程不认 tailscale.status（旧版）：不显示卡片，也不再问
	busy     bool   // 正在执行 set / login / reset
	opSeq    uint64 // 每次变更操作加一，防止旧轮询结果覆盖最新操作状态
	err      string

	advanced    bool   // 高级设置展开状态
	draftInit   bool   // 是否已从常驻进程同步过一次草稿
	draftDirty  bool   // 用户是否手动改过草稿（未保存前不被后台轮询覆盖）
	draftSeq    uint64 // 每次用户修改高级草稿加一，避免在途保存/重置回包覆盖新编辑
	hostname    string // 节点名草稿
	controlURL  string // Headscale / 自定义控制服务器地址草稿
	authKey     string // 一次性认证密钥，提交后立即清空
	disableBind bool   // 关闭物理网卡绑定，允许走系统代理/VPN
}

const (
	// tailscalePollFast 在启动中或等待登录/审批时快速轮询，让登录完成立刻反映到界面和二维码。
	tailscalePollFast = 2 * time.Second
	// tailscalePollSlow 在已连接时慢速轮询，同步 IP 变更或命令行操作。
	tailscalePollSlow = 15 * time.Second
	// tailscalePollIdle 在未开启时低频轮询，同步命令行开启操作。
	tailscalePollIdle = 30 * time.Second
	// tailscaleRetry 在手机页刚打开、初次查询失败（如常驻进程正在交接）时的重试间隔。
	tailscaleRetry = 5 * time.Second
)

// openExternalURL 在默认浏览器中打开外链；测试可替换以拦截系统命令。
// 在独立协程中运行 Run() 既可回收子进程，也能把非零退出状态反馈给界面。
var openExternalURL = func(raw string) error {
	return exec.Command("open", raw).Run()
}

func (v *tailscaleView) runningIP() string {
	if !v.loaded || v.old || v.st.State != tslink.StateRunning {
		return ""
	}
	return strings.TrimSpace(v.st.IP)
}

func (v *tailscaleView) pollInterval() time.Duration {
	switch v.st.State {
	case tslink.StateRunning:
		return tailscalePollSlow
	case tslink.StateDisabled:
		if v.st.Enabled {
			return tailscalePollFast
		}
		return tailscalePollIdle
	default:
		if v.st.Enabled {
			return tailscalePollFast
		}
		return tailscalePollIdle
	}
}

func (a *app) applyTailscaleStatus(st tslink.Status, syncDraft bool) {
	ts := &a.mobile.tailscale
	prevRunning := ts.st.State == tslink.StateRunning
	prevIP := strings.TrimSpace(ts.st.IP)
	ts.st = st
	ts.loaded = true
	ts.loadedAt = time.Now()
	ts.old = false
	if syncDraft || !ts.draftInit || !ts.draftDirty {
		ts.hostname = st.Hostname
		ts.controlURL = st.ControlURL
		ts.disableBind = st.DisableBindInterface
		ts.draftInit = true
		if syncDraft {
			ts.draftDirty = false
		}
	}
	nowRunning := st.State == tslink.StateRunning
	nowIP := strings.TrimSpace(st.IP)

	// 仅对明确选中内置 Tailscale 来源的地址（MobileAddressBuiltIn）做自动跟随或回退；
	// 手工输入的自定义地址（builtIn=false）即使碰巧与内置 IP 相同也绝不改写。
	addrUpdated := false
	builtInInvalidated := false
	if a.state.MobileAddressBuiltIn {
		switch {
		case nowRunning && nowIP != "":
			if a.state.MobileAddress != nowIP {
				a.state.MobileAddress = nowIP
				a.saveState()
				addrUpdated = true
				builtInInvalidated = true
			}
		default:
			if a.state.MobileAddress != "" || a.state.MobileAddressBuiltIn {
				a.state.MobileAddress = ""
				a.state.MobileAddressBuiltIn = false
				a.saveState()
				addrUpdated = true
				builtInInvalidated = true
			}
		}
	}

	if builtInInvalidated {
		// 原配对码仅包含已失效的内置 IP：立刻清掉旧码，并按非静默方式刷新（无可用地址时能报错提示）
		a.mobile.url, a.mobile.code, a.mobile.endpoint, a.mobile.qr = "", "", "", nil
	}

	if prevRunning != nowRunning || prevIP != nowIP || addrUpdated {
		a.requestMobilePairRefresh(builtInInvalidated)
	}
}

// markTailscaleOld 在任一 RPC 返回 CodeUnknown 时统一降级：清空缓存状态、隐藏卡片、停止轮询，
// 若选中的是内置 Tailscale 地址则清掉旧码、回退到自动并按非静默方式刷新配对码。
func (a *app) markTailscaleOld() {
	ts := &a.mobile.tailscale
	ts.old = true
	ts.loaded = false
	ts.st = tslink.Status{State: tslink.StateDisabled}
	if a.state.MobileAddressBuiltIn {
		a.state.MobileAddress = ""
		a.state.MobileAddressBuiltIn = false
		a.saveState()
		a.mobile.url, a.mobile.code, a.mobile.endpoint, a.mobile.qr = "", "", "", nil
		a.requestMobilePairRefresh(true)
	}
}

func (a *app) loadTailscale() {
	ts := &a.mobile.tailscale
	if ts.loading || ts.busy || a.c == nil {
		return
	}
	ts.loading = true
	seq := ts.opSeq
	go func() {
		var st tslink.Status
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := a.c.Call(ctx, "tailscale.status", nil, &st)
		a.update(func() {
			ts := &a.mobile.tailscale
			ts.loading = false
			if ts.opSeq != seq {
				// 期间有新的变更操作，丢弃本次过期的状态轮询
				return
			}
			ts.loadedAt = time.Now()
			if err != nil {
				var re *rpc.Error
				if errors.As(err, &re) && re.Code == rpc.CodeUnknown {
					a.markTailscaleOld()
				} else {
					// 瞬态失败（如常驻进程正在交接升级）解除 old 标记，允许页内重试发现新版
					ts.old = false
				}
				return
			}
			a.applyTailscaleStatus(st, false)
		})
	}()
}

func (a *app) pollTailscale() {
	c := ui.Current()
	ts := &a.mobile.tailscale
	if ts.loading || ts.busy || ts.old || a.c == nil {
		return
	}
	if wait := ts.pollInterval() - time.Since(ts.loadedAt); wait > 0 {
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(wait)
		return
	}
	a.loadTailscale()
}

func (a *app) toggleTailscale(m locales.Messages, on bool) {
	ts := &a.mobile.tailscale
	if ts.busy || a.c == nil {
		return
	}
	ts.busy = true
	ts.err = ""
	ts.opSeq++
	go func() {
		var st tslink.Status
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := a.c.Call(ctx, "tailscale.set", map[string]any{"enabled": on}, &st)
		a.update(func() {
			ts := &a.mobile.tailscale
			ts.busy = false
			if err != nil {
				var re *rpc.Error
				if errors.As(err, &re) && re.Code == rpc.CodeUnknown {
					a.markTailscaleOld()
				}
				ts.err = tailscaleErrText(m, err)
				return
			}
			a.applyTailscaleStatus(st, false)
		})
	}()
}

func (a *app) saveTailscaleAdvanced(m locales.Messages) {
	ts := &a.mobile.tailscale
	if ts.busy || a.c == nil {
		return
	}
	hostname := strings.TrimSpace(ts.hostname)
	controlURL := strings.TrimSpace(ts.controlURL)
	rawAuthKey := ts.authKey
	authKey := strings.TrimSpace(rawAuthKey)
	disableBind := ts.disableBind
	saveDraftSeq := ts.draftSeq

	params := map[string]any{
		"hostname":             hostname,
		"controlUrl":           controlURL,
		"disableBindInterface": disableBind,
	}
	if authKey != "" {
		params["authKey"] = authKey
		// 填了 AuthKey 但当前未开启时，一并开启让一次性密钥立即生效
		if !ts.st.Enabled {
			params["enabled"] = true
		}
	}

	ts.busy = true
	ts.err = ""
	ts.opSeq++
	go func() {
		var st tslink.Status
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := a.c.Call(ctx, "tailscale.set", params, &st)
		a.update(func() {
			ts := &a.mobile.tailscale
			ts.busy = false
			if err != nil {
				var re *rpc.Error
				if errors.As(err, &re) && re.Code == rpc.CodeUnknown {
					a.markTailscaleOld()
				}
				ts.err = tailscaleErrText(m, err)
				return
			}
			unchanged := ts.draftSeq == saveDraftSeq
			if unchanged || ts.authKey == rawAuthKey {
				ts.authKey = ""
			}
			a.applyTailscaleStatus(st, unchanged)
		})
	}()
}

func (a *app) loginTailscale(m locales.Messages) {
	ts := &a.mobile.tailscale
	if ts.busy || a.c == nil {
		return
	}
	ts.busy = true
	ts.err = ""
	ts.opSeq++
	go func() {
		var st tslink.Status
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := a.c.Call(ctx, "tailscale.login", nil, &st)
		a.update(func() {
			ts := &a.mobile.tailscale
			ts.busy = false
			if err != nil {
				var re *rpc.Error
				if errors.As(err, &re) && re.Code == rpc.CodeUnknown {
					a.markTailscaleOld()
				}
				ts.err = tailscaleErrText(m, err)
				return
			}
			a.applyTailscaleStatus(st, false)
		})
	}()
}

func (a *app) resetTailscale(m locales.Messages) {
	ts := &a.mobile.tailscale
	if ts.busy || a.c == nil {
		return
	}
	a.settingsConfirm(m.TailscaleResetConfirm(), m.TailscaleResetBody(), m.TailscaleReset(), func() {
		go func() {
			type resetPermit struct {
				ok       bool
				draftSeq uint64
				authKey  string
			}
			permitCh := make(chan resetPermit, 1)
			a.update(func() {
				ts := &a.mobile.tailscale
				if ts.busy || a.c == nil {
					permitCh <- resetPermit{}
					return
				}
				ts.busy = true
				ts.err = ""
				ts.opSeq++
				permitCh <- resetPermit{ok: true, draftSeq: ts.draftSeq, authKey: ts.authKey}
			})
			permit := <-permitCh
			if !permit.ok {
				return
			}
			var res struct {
				Status       tslink.Status `json:"status"`
				LoggedOut    bool          `json:"loggedOut"`
				LogoutError  string        `json:"logoutError"`
				LocalCleared bool          `json:"localCleared"`
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			err := a.c.Call(ctx, "tailscale.reset", nil, &res)
			a.update(func() {
				ts := &a.mobile.tailscale
				ts.busy = false
				if err != nil {
					var re *rpc.Error
					if errors.As(err, &re) && re.Code == rpc.CodeUnknown {
						a.markTailscaleOld()
					}
					ts.err = tailscaleErrText(m, err)
					return
				}
				unchanged := ts.draftSeq == permit.draftSeq
				if unchanged || ts.authKey == permit.authKey {
					ts.authKey = ""
				}
				a.applyTailscaleStatus(res.Status, unchanged)
				if res.LogoutError != "" {
					ts.err = m.TailscaleResetLocalOnly(errtext.Message(res.LogoutError))
				}
			})
		}()
	})
}

func (a *app) openTailscaleAuthURL(m locales.Messages, raw string) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		a.mobile.tailscale.err = m.TailscaleInvalidAuthURL()
		return
	}
	a.mobile.tailscale.err = ""
	target := u.String()
	go func() {
		if err := openExternalURL(target); err != nil {
			a.update(func() {
				a.mobile.tailscale.err = errtext.Text(err)
			})
		}
	}()
}

var tailscaleStates = map[tslink.State]struct{ label, note func(locales.Messages) string }{
	tslink.StateStarting:         {locales.Messages.TailscaleStarting, locales.Messages.TailscaleStartingNote},
	tslink.StateNeedsLogin:       {locales.Messages.TailscaleNeedsLogin, locales.Messages.TailscaleNeedsLoginNote},
	tslink.StateNeedsMachineAuth: {locales.Messages.TailscaleNeedsApproval, locales.Messages.TailscaleNeedsApprovalNote},
	tslink.StateRunning:          {locales.Messages.TailscaleRunning, locales.Messages.TailscaleRunningNote},
	tslink.StateStopped:          {locales.Messages.TailscaleStopped, locales.Messages.TailscaleStoppedNote},
	tslink.StateError:            {locales.Messages.TailscaleError, locales.Messages.TailscaleStoppedNote},
}

// mobileTailscaleCard 是「内置 Tailscale」卡片：一键开关内置节点、引导浏览器登录、展示 100.x IP 与高级设置。
// 常驻进程是旧版、问不到状态时不显示。
func (a *app) mobileTailscaleCard() {
	c := ui.Current()
	ts := &a.mobile.tailscale
	if !ts.loaded {
		if !ts.old && !ts.loading && a.c != nil {
			if wait := tailscaleRetry - time.Since(ts.loadedAt); wait > 0 {
				// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
				c.After(wait)
			} else {
				a.loadTailscale()
			}
		}
		return
	}
	a.pollTailscale()
	t := c.Theme()
	m := L()
	st := ts.st
	stateInfo, known := tailscaleStates[st.State]

	// 与手机页同栏卡片（mobile.go、relay.go）保持 20px 内边距，保证标题与输入边缘对齐
	card().Style(s.Padding(20)).Children(func() {
		ui.Column().Style(s.Gap(12)).Children(func() {
			// 标题行 + 总开关
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				title := m.TailscaleTitle()
				if (st.Enabled || st.State != tslink.StateDisabled) && known {
					title = m.TailscaleTitleState(stateInfo.label(m))
				}
				cardTitle(title)
				ui.Spacer()
				on := st.Enabled
				// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep on in a *ui.Signal and pass it
				// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
				// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if ui.Switch(&on).Key("tailscale-enable").Label(m.TailscaleTitle()).Disabled(ts.busy).Changed() {
					a.toggleTailscale(m, on)
				}
			})

			// 主体状态
			// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			switch st.State {
			case tslink.StateRunning:
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					// TODO(mygo 1.0): .Background(colors(t).sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Box().Style(s.Width(7), s.Height(7), s.Radius(full(7)), s.Background(colors(t).sage))
					if st.IP != "" {
						ui.Text(st.IP).Style(s.FontSize(fsBody), s.Font(monoFont), s.NoShrink(true))
					}
					nodeName := st.DNSName
					if nodeName == "" {
						nodeName = st.Hostname
					}
					if nodeName != "" {
						ui.Text(nodeName).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Grow(1), s.Shrink(1))
					} else {
						ui.Spacer()
					}
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if st.IP != "" && pressable(textButton(m.CommonCopy())).Clicked() {
						c.WriteClipboard(st.IP)
					}
				})
				ui.Text(m.TailscaleRunningNote()).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5))

			case tslink.StateNeedsLogin:
				ui.Text(m.TailscaleNeedsLoginNote()).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5))
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					if st.AuthURL != "" {
						// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
						pressable(accentButton(m.TailscaleOpenLogin())).Tooltip(m.TailscaleOpenLoginTip()).OnClick(func() {
							a.openTailscaleAuthURL(m, st.AuthURL)
						})
						// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
						pressable(textButton(m.TailscaleCopyLoginURL())).OnClick(func() {
							c.WriteClipboard(st.AuthURL)
						})
					}
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					pressable(textButton(m.TailscaleRefreshLogin())).Disabled(ts.busy).OnClick(func() {
						a.loginTailscale(m)
					})
				})

			case tslink.StateStarting, tslink.StateNeedsMachineAuth:
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					// TODO(mygo 1.0): .Background(colors(t).honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Box().Style(s.Width(7), s.Height(7), s.Radius(full(7)), s.Background(colors(t).honey))
					ui.Text(stateInfo.note(m)).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5), s.Grow(1), s.Shrink(1))
				})

			case tslink.StateDisabled:
				if st.Enabled {
					ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
						// TODO(mygo 1.0): .Background(colors(t).honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Box().Style(s.Width(7), s.Height(7), s.Radius(full(7)), s.Background(colors(t).honey))
						ui.Text(m.TailscaleStartingNote()).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5), s.Grow(1), s.Shrink(1))
					})
				} else {
					ui.Text(m.TailscaleNote()).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5))
				}

			default:
				if known {
					ui.Text(stateInfo.note(m)).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5))
				} else {
					ui.Text(m.TailscaleNote()).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5))
				}
			}

			// 错误提示（操作报错优先于后台状态 Error）
			errMsg := ts.err
			if errMsg == "" && st.Error != "" {
				errMsg = errtext.Message(st.Error)
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if errMsg != "" {
				ui.Text(errMsg).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger), s.LineHeight(1.45))
			}

			// 高级设置折叠区
			a.tailscaleAdvancedSection()
		})
	})
}

func (a *app) tailscaleAdvancedSection() {
	m := L()
	ts := &a.mobile.tailscale

	hline()
	advRow := ui.Row().Key("ts-advanced-toggle").Style(s.Padding(4, 0), s.Gap(8), s.Align(s.Center))
	// TODO(mygo 1.0): this handler changes ts.advanced, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
	advRow.OnClick(func() {
		ts.advanced = !ts.advanced
	})
	advRow.Children(func() {
		ui.Text(m.TailscaleAdvanced()).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.TextMuted))
		ui.Spacer()
		label := m.MobileExpand()
		if ts.advanced {
			label = m.MobileCollapse()
		}
		ui.Text(label).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
	})

	if !ts.advanced {
		return
	}

	ui.Column().Style(s.Gap(12)).Children(func() {
		ui.Column().Style(s.Gap(4)).Children(func() {
			ui.Text(m.TailscaleHostname()).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.TextMuted))
			// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
			in := fieldInput(&ts.hostname, m.TailscaleHostnamePlaceholder()).Disabled(ts.busy)
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			if in.Changed() {
				ts.draftDirty = true
				ts.draftSeq++
			}
			in.OnSubmit(func() {
				a.saveTailscaleAdvanced(m)
			})
		})

		ui.Column().Style(s.Gap(4)).Children(func() {
			ui.Text(m.TailscaleControlURL()).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.TextMuted))
			// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
			in := fieldInput(&ts.controlURL, m.TailscaleControlURLPlaceholder()).Disabled(ts.busy)
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			if in.Changed() {
				ts.draftDirty = true
				ts.draftSeq++
			}
			in.OnSubmit(func() {
				a.saveTailscaleAdvanced(m)
			})
		})

		ui.Column().Style(s.Gap(4)).Children(func() {
			ui.Text(m.TailscaleAuthKey()).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.TextMuted))
			// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
			in := fieldInput(&ts.authKey, m.TailscaleAuthKeyPlaceholder()).Password(true).Disabled(ts.busy)
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			if in.Changed() {
				ts.draftSeq++
			}
			in.OnSubmit(func() {
				a.saveTailscaleAdvanced(m)
			})
			ui.Text(m.TailscaleAuthKeyNote()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.45))
		})

		ui.Column().Style(s.Gap(4)).Children(func() {
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Text(m.TailscaleDisableBind()).Style(s.FontSize(fsBody), s.Grow(1), s.Shrink(1))
				// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep ts.disableBind in a *ui.Signal and pass it
				// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
				// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if ui.Switch(&ts.disableBind).Key("ts-disable-bind").Label(m.TailscaleDisableBind()).Disabled(ts.busy).Changed() {
					ts.draftDirty = true
					ts.draftSeq++
				}
			})
			ui.Text(m.TailscaleDisableBindNote()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.45))
		})

		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			pressable(textButton(m.CommonSave())).Disabled(ts.busy).OnClick(func() {
				a.saveTailscaleAdvanced(m)
			})
			ui.Spacer()
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			pressable(textButton(m.TailscaleReset())).Tooltip(m.TailscaleResetTip()).Disabled(ts.busy).OnClick(func() {
				a.resetTailscale(m)
			})
		})
	})
}

func tailscaleErrText(m locales.Messages, err error) string {
	var re *rpc.Error
	switch {
	case errors.As(err, &re) && re.Code == rpc.CodeUnknown:
		return m.TailscaleOldDaemon()
	case errors.As(err, &re):
		return errtext.Message(re.Message)
	}
	return errtext.Text(err)
}
