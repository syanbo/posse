package app

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/remote"
	"posse/internal/winkfold"
	"posse/locales"
)

// TODO(mygo 1.0): a ui.ScrollState is made with ui.NewScrollState() and bound with .TrackScroll(state); read its X(), Y(), MaxX() and MaxY(), and scroll with state.ScrollTo(x, y) (math.MaxFloat32 is the end)
type hostDialogState struct {
	open         bool
	gen          uint64
	tab          int         // hostTabOverview / hostTabMobile / hostTabSettings（仅编辑已有主机时有效）
	editing      remote.Host // ID 为空表示添加
	target       string
	name         string
	icon         string
	iconImage    string
	avatar       string
	avatarPicker winkfoldPickerState
	pickingIcon  bool
	user         string
	port         string
	home         string
	exe          string
	nameTouched  bool
	portAuto     bool // 端口由粘贴的 ssh 命令自动填入，替换目标时自动清理
	advanced     bool
	submitted    bool
	saving       bool
	hints        []string
	fieldErr     map[string]string
	err          string
	aliases      []remote.Alias
	aliasesDone  bool
	overviewH    float32 // 概览页签的滚动区高度，供其余页签对齐以避免切换抖动
	lastTab      int
	tabScroll    [3]ui.ScrollState
	detail       hostDetailState
	mobile       hostMobileState
}

func (a *app) openHostDialog(editing remote.Host) {
	a.openHostDialogTab(editing, hostTabSettings)
}

func (a *app) openHostDetails(h remote.Host) {
	a.openHostDialogTab(h, hostTabOverview)
}

func (a *app) openHostDialogTab(editing remote.Host, tab int) {
	owner := a.windowOwner()
	if owner.hostDlg.open {
		owner.dropHostIconFile(owner.hostDlg.iconImage, owner.hostDlg.editing.IconImage)
	}
	owner.cancelHostDetails()
	owner.loadHostMenu()
	d := &owner.hostDlg
	nextGen := d.gen + 1
	if editing.ID == "" {
		tab = hostTabSettings
	}
	*d = hostDialogState{
		open:        true,
		gen:         nextGen,
		tab:         tab,
		editing:     editing,
		target:      editing.Target,
		name:        editing.Name,
		icon:        editing.Icon,
		iconImage:   editing.IconImage,
		avatar:      editing.Avatar,
		user:        editing.User,
		home:        editing.Home,
		exe:         editing.Executable,
		nameTouched: editing.ID != "",
		advanced:    editing.User != "" || editing.Port != 0 || editing.Home != "" || editing.Executable != "",
		fieldErr:    map[string]string{},
		lastTab:     -1,
	}
	if editing.Port != 0 {
		d.port = strconv.Itoa(editing.Port)
	}
	if editing.ID != "" {
		switch tab {
		case hostTabOverview:
			a.refreshHostDetails(owner, d)
		case hostTabMobile:
			a.refreshHostMobile(owner, d, false, false)
		}
	}
	go func(gen uint64) {
		homeDir, _ := os.UserHomeDir()
		aliases := remote.ConfigAliases(homeDir)
		owner.update(func() {
			if owner.hostDlg.open && owner.hostDlg.gen == gen {
				owner.hostDlg.aliases = aliases
				owner.hostDlg.aliasesDone = true
			}
		})
	}(nextGen)
}

func (a *app) hostDialog() {
	c := ui.Current()
	owner := a.windowOwner()
	d := &owner.hostDlg
	if !d.open {
		return
	}
	t, p, m := c.Theme(), colors(c.Theme()), L()
	isEdit := d.editing.ID != ""
	onOverview := isEdit && d.tab == hostTabOverview
	onMobile := isEdit && d.tab == hostTabMobile
	onInfoTab := onOverview || onMobile
	title := m.HostDialogAddTitle()
	if isEdit {
		if onInfoTab {
			title = m.HostDialogDetailsTitle(d.editing.Name)
		} else {
			title = m.HostDialogEditTitle(d.editing.Name)
		}
	}

	// 直接传 &d.open 让 mygo 的 Escape 生效；点遮罩或保存中恢复打开，避免误点丢掉表单内容
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep d.open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	modal := ui.Modal(&d.open, func() {
		ui.Column().Style(s.Width(hostDialogWidth()), s.Gap(12)).Children(func() {
			titleText(title, fsTitle)

			if isEdit {
				settingsLabel := m.HostTabSettings()
				if a.hostDialogDirty(d) {
					settingsLabel += " *"
				}
				// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
				if segmented(&d.tab, m.HostTabLabel(), m.HostTabOverview(), m.HostTabMobile(), settingsLabel) {
					switch d.tab {
					case hostTabOverview:
						owner.cancelHostMobile()
						d.mobile.liveKey = ""
						a.refreshHostDetails(owner, d)
					case hostTabMobile:
						owner.cancelHostDetails()
						a.refreshHostMobile(owner, d, false, false)
					default:
						owner.cancelHostDetails()
						d.mobile.liveKey = ""
					}
				}
				onOverview = d.tab == hostTabOverview
				onMobile = d.tab == hostTabMobile
				onInfoTab = onOverview || onMobile
			}

			var submit bool
			// TODO(mygo 1.0): c.Size() returns a ui.Reader[ui.Size] (.Get().Width, .Get().Height) in 1.0: read it with Get in a binding to follow it
			_, wh := c.Size()
			scrollMax := max(sz(240), min(wh-sz(220), sz(560)))
			if isEdit {
				scrollMax = max(sz(240), min(wh-sz(180), sz(760)))
			}

			// 滚动区向两边扩到弹窗内边距里，内容再缩回来：滚动条落在右边留白上，不压输入框和按钮；上下留 2px 防聚焦框被裁
			scroll := ui.ScrollView().Key("host-dialog-scroll").Style(s.Margin(0, -cardPad))
			if isEdit {
				if d.lastTab == hostTabOverview {
					if h := scroll.LayoutBounds().H; h > 0 {
						d.overviewH = h
					}
				}
				if d.tab >= 0 && d.tab < len(d.tabScroll) {
					scroll.TrackScroll(&d.tabScroll[d.tab])
				}
				d.lastTab = d.tab
			}
			if isEdit && !onOverview && d.overviewH > 0 {
				// TODO(mygo 1.0): .Height is an attribute now: put s.Height(…) in the element's Style, given a signal or a function of the state
				scroll.Height(min(d.overviewH, scrollMax))
			} else {
				// TODO(mygo 1.0): .MaxHeight is an attribute now: put s.MaxHeight(…) in the element's Style, given a signal or a function of the state
				scroll.MaxHeight(scrollMax)
			}
			scroll.Children(func() {
				ui.Column().Style(s.Gap(12), s.Padding(2, cardPad)).Children(func() {
					if onOverview {
						a.hostOverviewTab(owner, d)
						return
					}
					if onMobile {
						a.hostMobileTab(owner, d)
						return
					}
					// SSH 目标
					ui.Column().Style(s.Gap(4)).Children(func() {
						ui.Text(m.HostFieldTarget()).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.TextMuted))
						// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
						inp := fieldInput(&d.target, m.HostFieldTargetPlaceholder()).Label(m.HostFieldTarget()).AutoFocus()
						// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
						if inp.Changed() {
							a.onHostTargetChanged(m, d)
						}
						// TODO(mygo 1.0): this handler changes submit, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
						inp.OnSubmit(func() {
							submit = true
						})
						// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
						if msg := d.fieldErr["target"]; msg != "" {
							ui.Text(msg).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
						} else {
							for _, hint := range d.hints {
								ui.Text(hint).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
							}
							if dup := a.duplicateEndpointName(d); dup != "" {
								ui.Text(m.HostDuplicateEndpoint(dup)).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
							}
						}
					})

					// ~/.ssh/config 候选（仅添加时显示，最多 6 条，按目标前缀筛选）
					// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					if !isEdit {
						filtered := filterAliases(d.aliases, d.target)
						if len(filtered) > 0 {
							ui.Column().Style(s.Gap(4)).Children(func() {
								ui.Text(m.HostSshConfig()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
								ui.Column().Style(s.Gap(2)).Children(func() {
									for _, al := range filtered {
										row := ui.Row().Key("ssh-alias-"+al.Name).Style(s.Height(sz(28)), s.Padding(0, 8), s.Gap(8), s.Radius(rRow), s.Align(s.Center)).Role(ui.RoleButton).Label(al.Name)
										bg := s.Transparent
										// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
										if row.Hovered() {
											bg = p.wash
										}
										// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
										// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
										row.Background(row.AnimateColor("bg", bg, hover)).Children(func() {
											ui.Icon(iconHost).Style(s.FontSize(smallIcon()), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
											ui.Text(al.Name).Style(s.FontSize(fsBody), s.TextColor(s.Palette.Text), s.SingleLine(true), s.NoShrink(true))
											if hint := al.Hint(); hint != "" {
												ui.Text(hint).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0))
											}
										})
										// TODO(mygo 1.0): this handler changes d.target, d.hints, d.port, d.portAuto, d.name, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
										row.OnClick(func() {
											d.target = al.Name
											d.hints = nil
											if d.portAuto {
												d.port, d.portAuto = "", false
											}
											if !d.nameTouched {
												d.name = remote.DeriveName(al.Name)
											}
											if d.submitted {
												a.validateHostDialog(m, d)
											}
										})
									}
								})
							})
						}
					}

					// 名称
					ui.Column().Style(s.Gap(4)).Children(func() {
						ui.Text(m.HostFieldName()).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.TextMuted))
						placeholder := remote.DeriveName(d.target)
						// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
						inp := fieldInput(&d.name, placeholder).Label(m.HostFieldName())
						// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
						if inp.Changed() {
							d.nameTouched = strings.TrimSpace(d.name) != ""
							if d.submitted {
								a.validateHostDialog(m, d)
							}
						}
						inp.OnSubmit(func() {
							submit = true
						})
						// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
						if msg := d.fieldErr["name"]; msg != "" {
							ui.Text(msg).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
						}
					})

					// 图标（自定义 Emoji/文字、内置头像或图片，留空则按主机 ID 自动分配内置头像）
					ui.Column().Style(s.Gap(6)).Children(func() {
						ui.Text(m.HostFieldIcon()).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.TextMuted))
						draftHost, _, _ := a.buildHostFromDialog(d)
						previewMono := "SH"
						if cands := monogramCandidates(draftHost.Name); len(cands) > 0 {
							previewMono = cands[0]
						}
						curRef := ""
						if strings.TrimSpace(d.icon) == "" && d.iconImage == "" {
							curRef = d.avatar
						}
						ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
							winkfoldClickablePreview("host-icon-preview-btn", rControl, m.AvatarPresetChoose(), d.saving, func() {
								d.avatarPicker.toggle(curRef, winkfold.DefaultPackHost)
							}, func() {
								// TODO(mygo 1.0): .Background(p.tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
								ui.Box().Key("host-icon-preview").Style(s.Width(navigationBox()), s.Height(navigationBox()), s.NoShrink(true), s.Radius(rControl), s.Align(s.Center), s.Justify(s.Center), s.Background(p.tint), s.BorderWidth(hairline), s.BorderColor(s.Palette.
									Accent)).Children(func() {
									a.hostTileGlyph(draftHost, previewMono, s.Palette.Accent)
								})
							})
							ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
								// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
								inp := fieldInput(&d.icon, m.ProjectIconTextPlaceholder()).Label(m.HostFieldIcon())
								inp.OnSubmit(func() {
									submit = true
								})
							})
						})
						pickLabel := m.ProjectIconChooseImage()
						if d.pickingIcon {
							pickLabel = m.ProjectIconChoosing()
						}
						winkfoldActionBar(winkfoldActionOpts{
							key:         "host-icon",
							picker:      &d.avatarPicker,
							currentRef:  curRef,
							defaultPack: winkfold.DefaultPackHost,
							pickLabel:   pickLabel,
							picking:     d.pickingIcon,
							disabled:    d.saving,
							hasCustom:   strings.TrimSpace(d.icon) != "" || d.iconImage != "" || d.avatar != "",
							resetLabel:  m.CommonResetToDefault(),
							onRandom: func(ref string) {
								owner.dropHostIconFile(d.iconImage, d.editing.IconImage)
								d.icon, d.iconImage = "", ""
								d.avatar = ref
							},
							onPickImage: func() {
								d.pickingIcon = true
								go a.pickHostIcon(m, owner.home, d.gen, draftHost.Name)
							},
							onReset: func() {
								owner.dropHostIconFile(d.iconImage, d.editing.IconImage)
								d.icon, d.iconImage, d.avatar = "", "", ""
							},
						})
						winkfoldPickerPanel("host-icon-wf", &d.avatarPicker, curRef, winkfold.DefaultPackHost, false, func(ref string) {
							owner.dropHostIconFile(d.iconImage, d.editing.IconImage)
							d.icon, d.iconImage = "", ""
							d.avatar = ref
						})
					})

					// 折叠高级设置
					ui.Column().Style(s.Gap(8)).Children(func() {
						hline()
						chev := iconChevron
						if d.advanced {
							chev = iconDown
						}
						toggle := ui.Row().Key("host-advanced-toggle").Style(s.Height(sz(24)), s.Padding(0, 4), s.Margin(0, 0, 0, -4), s.Gap(6), s.Radius(rSmall), s.Align(s.Center), s.AlignSelf(s.Start)).Role(ui.RoleButton).Label(m.HostAdvanced())
						// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
						if toggle.Hovered() {
							// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
							toggle.Background(p.wash)
						}
						toggle.Children(func() {
							ui.Icon(chev).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
							ui.Text(m.HostAdvanced()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
						})
						// TODO(mygo 1.0): this handler changes d.advanced, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
						toggle.OnClick(func() {
							d.advanced = !d.advanced
						})
						// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
						if d.advanced {
							ui.Column().Style(s.Gap(8)).Children(func() {
								ui.Row().Style(s.Gap(8)).Children(func() {
									ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
										ui.Text(m.HostFieldUser()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
										// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
										// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
										if fieldInput(&d.user, "").Label(m.HostFieldUser()).Changed() && d.submitted {
											a.validateHostDialog(m, d)
										}
									})
									ui.Column().Style(s.Width(sz(100)), s.NoShrink(true), s.Gap(4)).Children(func() {
										ui.Text(m.HostFieldPort()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
										// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
										// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
										if fieldInput(&d.port, "22").Label(m.HostFieldPort()).Changed() {
											d.portAuto = false
											if d.submitted {
												a.validateHostDialog(m, d)
											}
										}
									})
								})
								if msg := d.fieldErr["user"]; msg != "" {
									ui.Text(msg).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
								}
								if msg := d.fieldErr["port"]; msg != "" {
									ui.Text(msg).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
								}
								ui.Column().Style(s.Gap(4)).Children(func() {
									ui.Text(m.HostFieldHome()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
									// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
									// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
									if fieldInput(&d.home, "~/.posse").Label(m.HostFieldHome()).Changed() && d.submitted {
										a.validateHostDialog(m, d)
									}
									if msg := d.fieldErr["home"]; msg != "" {
										ui.Text(msg).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
									}
								})
								ui.Column().Style(s.Gap(4)).Children(func() {
									ui.Text(m.HostFieldExecutable()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
									// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
									// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
									if fieldInput(&d.exe, m.HostFieldExecutablePlaceholder()).Label(m.HostFieldExecutable()).Changed() && d.submitted {
										a.validateHostDialog(m, d)
									}
									if msg := d.fieldErr["exe"]; msg != "" {
										ui.Text(msg).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
									}
								})
							})
						}
					})
				})
			})

			upgrading := false
			if isEdit && owner.views != nil {
				if tv := owner.views.all[d.editing.ID]; tv != nil {
					upgrading = tv.upgrading.Load()
				}
			}
			reconnectLive := isEdit && !onInfoTab && a.editingLiveConnectionChanged(d)
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if reconnectLive && upgrading {
				// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(m.HostUpgradeLockNote()).Style(s.FontSize(fsSmall), s.TextColor(p.honey))
			} else if reconnectLive {
				ui.Text(m.HostEditLiveNote()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if !onInfoTab && d.err != "" {
				ui.Text(d.err).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
			}

			// 底部按钮行
			ui.Row().Style(s.Gap(8), s.Align(s.Center), s.Padding(8, 0, 0, 0)).Children(func() {
				if isEdit {
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					rm := confirmButton(pressable(textButton(m.HostRemove()).Style(s.TextColor(s.Palette.Danger)).Disabled(d.saving || upgrading)))
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if rm.Clicked() && !d.saving && !upgrading {
						editing := d.editing
						owner.cancelHostDetails()
						owner.dropHostIconFile(d.iconImage, d.editing.IconImage)
						d.open = false
						a.confirmRemoveHost(m, editing)
					}
				}
				ui.Spacer()
				if onInfoTab {
					// TODO(mygo 1.0): this handler changes d.open, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					confirmButton(pressable(textButton(m.CommonClose()))).OnClick(func() {
						owner.cancelHostDetails()
						owner.dropHostIconFile(d.iconImage, d.editing.IconImage)
						d.open = false
					})
					return
				}
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if confirmButton(pressable(textButton(m.CommonCancel()).Disabled(d.saving))).Clicked() && !d.saving {
					owner.cancelHostDetails()
					owner.dropHostIconFile(d.iconImage, d.editing.IconImage)
					d.open = false
				}
				primary := m.HostAddConnect()
				if isEdit {
					primary = m.CommonSave()
					if reconnectLive {
						primary = m.HostSaveReconnect()
					}
				}
				submitDisabled := d.saving || (reconnectLive && upgrading)
				// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if confirmButton(pressable(accentButton(primary).Disabled(submitDisabled))).Clicked() && !submitDisabled {
					submit = true
				}
			})

			if submit && !d.saving && !(reconnectLive && upgrading) {
				a.submitHostDialog(m, d, reconnectLive)
			}
		})
	}).Key("host-dialog")

	// TODO(mygo 1.0): .ClickedOutside is not in 1.0: see docs/ui/migration.md
	if modal.ClickedOutside() || d.saving {
		d.open = true
	} else if !d.open {
		owner.cancelHostDetails()
		owner.dropHostIconFile(d.iconImage, d.editing.IconImage)
	}
}

func (a *app) onHostTargetChanged(m locales.Messages, d *hostDialogState) {
	d.hints = nil
	if parsed, ignored, ok := remote.ParseSSHCommand(d.target); ok {
		d.target = parsed.Target
		if parsed.Port != 0 {
			d.port = strconv.Itoa(parsed.Port)
			d.portAuto = true
			d.advanced = true
			d.hints = append(d.hints, m.HostParsedPort(parsed.Port))
		} else if d.portAuto {
			d.port, d.portAuto = "", false
		}
		if len(ignored) > 0 {
			d.hints = append(d.hints, m.HostParsedIgnored(strings.Join(ignored, ", ")))
		}
	} else if d.portAuto {
		d.port, d.portAuto = "", false
	}
	if !d.nameTouched {
		d.name = remote.DeriveName(d.target)
	}
	if d.submitted {
		a.validateHostDialog(m, d)
	}
}

func (a *app) buildHostFromDialog(d *hostDialogState) (remote.Host, int, bool) {
	target := strings.TrimSpace(d.target)
	name := strings.TrimSpace(d.name)
	if name == "" {
		name = remote.DeriveName(target)
	}
	portVal := 0
	portOK := true
	if p := strings.TrimSpace(d.port); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			portOK = false
		} else {
			portVal = n
		}
	}
	iconText := strings.TrimSpace(d.icon)
	iconImg := ""
	avatar := ""
	if iconText == "" {
		iconImg = d.iconImage
		if iconImg == "" {
			avatar = d.avatar
		}
	}
	h := remote.Host{
		ID:         d.editing.ID,
		Name:       name,
		Target:     target,
		User:       strings.TrimSpace(d.user),
		Port:       portVal,
		Home:       strings.TrimSpace(d.home),
		Executable: strings.TrimSpace(d.exe),
		Icon:       iconText,
		IconImage:  iconImg,
		Avatar:     avatar,
	}
	return h, portVal, portOK
}

func (a *app) validateHostDialog(m locales.Messages, d *hostDialogState) (remote.Host, bool) {
	d.fieldErr = map[string]string{}
	d.err = ""
	h, _, portOK := a.buildHostFromDialog(d)
	if h.Target == "" {
		d.fieldErr["target"] = m.HostErrTargetRequired()
	} else if err := (remote.Host{Name: "x", Target: h.Target}).Validate(); err != nil {
		d.fieldErr["target"] = m.HostErrTargetInvalid()
	}
	if h.Name != "" {
		for _, existing := range a.windowOwner().hostMenu.hosts {
			if existing.ID != h.ID && existing.Name == h.Name {
				d.fieldErr["name"] = m.HostErrNameTaken()
				break
			}
		}
	}
	if !portOK {
		d.fieldErr["port"] = m.HostErrPort()
		d.advanced = true
	}
	if h.User != "" && strings.Contains(h.Target, "@") {
		d.fieldErr["user"] = m.HostErrUserConflict()
		d.advanced = true
	}
	for field, p := range map[string]string{"home": h.Home, "exe": h.Executable} {
		if p != "" && ((!filepath.IsAbs(p) && !strings.HasPrefix(p, "~/")) || strings.ContainsAny(p, "\x00\r\n")) {
			d.fieldErr[field] = m.HostErrPath()
			d.advanced = true
		}
	}
	return h, len(d.fieldErr) == 0
}

func (a *app) duplicateEndpointName(d *hostDialogState) string {
	h, _, portOK := a.buildHostFromDialog(d)
	if !portOK || h.Target == "" {
		return ""
	}
	for _, existing := range a.windowOwner().hostMenu.hosts {
		if existing.ID == h.ID {
			continue
		}
		if existing.Target == h.Target && existing.User == h.User && existing.Port == h.Port {
			return existing.Name
		}
	}
	return ""
}

func (a *app) isHostUpgrading(id string) bool {
	if id == "" || id == localHostID {
		return false
	}
	owner := a.windowOwner()
	if owner == nil || owner.views == nil {
		return false
	}
	v := owner.views.all[id]
	return v != nil && v.upgrading.Load()
}

func (a *app) editingLiveConnectionChanged(d *hostDialogState) bool {
	if d.editing.ID == "" || a.views == nil {
		return false
	}
	view := a.views.all[d.editing.ID]
	upgrading := view != nil && view.upgrading.Load()
	if view == nil || (!upgrading && !view.connecting && (view.host == nil || !view.host.snapshot().Connected)) {
		return false
	}
	h, _, portOK := a.buildHostFromDialog(d)
	if !portOK {
		return true
	}
	return h.Target != d.editing.Target || h.User != d.editing.User || h.Port != d.editing.Port || h.Home != d.editing.Home || h.Executable != d.editing.Executable
}

func (a *app) submitHostDialog(m locales.Messages, d *hostDialogState, reconnectLive bool) {
	d.submitted = true
	h, ok := a.validateHostDialog(m, d)
	if !ok {
		return
	}
	isEdit := h.ID != ""
	owner := a.windowOwner()
	if isEdit && owner.isHostUpgrading(h.ID) && (reconnectLive || a.editingLiveConnectionChanged(d)) {
		d.err = m.HostUpgradeLockNote()
		return
	}
	var expected *remote.Host
	if isEdit {
		cp := d.editing
		expected = &cp
	}
	gen := d.gen
	d.saving = true
	go func() {
		saved, err := remote.PutUnique(owner.home, h, expected)
		owner.update(func() {
			if owner.hostDlg.gen != gen {
				return
			}
			owner.hostDlg.saving = false
			if err != nil {
				owner.hostDlg.err = errtext.Text(err)
				return
			}
			owner.loadHostMenu()
			oldImg := owner.hostDlg.editing.IconImage
			draftImg := owner.hostDlg.iconImage
			if draftImg != saved.IconImage {
				owner.dropHostIconFile(draftImg, saved.IconImage)
			}
			if oldImg != "" && oldImg != saved.IconImage {
				owner.removeHostIconFile(oldImg)
			}
			owner.hostDlg.open = false
			if !isEdit {
				owner.selectRemoteHost(saved)
			} else if reconnectLive && !owner.isHostUpgrading(saved.ID) {
				owner.hosts.disconnect(saved.ID)
				owner.selectRemoteHost(saved)
			}
		})
	}()
}

func (a *app) confirmRemoveHost(m locales.Messages, h remote.Host) {
	owner := a.windowOwner()
	if owner.isHostUpgrading(h.ID) {
		return
	}
	a.confirm(m.HostRemoveTitle(h.Name), m.HostRemoveBody(), m.CommonRemove(), func() {
		// 确认弹开期间若已进入热升级，落盘前再次复查并拒绝移除，避免删掉正在升级的主机配置。
		if owner.isHostUpgrading(h.ID) {
			return
		}
		// 先在锁内核对并落盘移除，确认写盘成功后再切换视图与回收连接
		err := remote.RemoveIf(owner.home, h)
		owner.update(func() {
			owner.loadHostMenu()
			if err != nil {
				owner.displayed().err = errtext.Text(err)
				return
			}
			if h.IconImage != "" {
				owner.removeHostIconFile(h.IconImage)
			}
			if owner.views != nil && (owner.views.active.Load().viewID == h.ID || owner.views.target.viewID == h.ID) {
				if owner.hosts != nil {
					owner.hosts.disconnect(h.ID)
				}
				owner.selectLocalHost()
			} else if owner.hosts != nil {
				owner.hosts.disconnect(h.ID)
			}
			owner.setHostManuallyDisconnected(h.ID, false)
		})
	})
}

func filterAliases(aliases []remote.Alias, query string) []remote.Alias {
	q := strings.ToLower(strings.TrimSpace(query))
	var out []remote.Alias
	for _, al := range aliases {
		if q != "" && !strings.HasPrefix(strings.ToLower(al.Name), q) && !strings.Contains(strings.ToLower(al.HostName), q) {
			continue
		}
		out = append(out, al)
		if len(out) >= 6 {
			break
		}
	}
	return out
}
