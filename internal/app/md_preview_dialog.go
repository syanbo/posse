package app

import (
	"cmp"
	"fmt"
	"math"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/mermaid/diagram"
	"posse/locales"
)

type mdPreviewKind uint8

const (
	mdPreviewNone mdPreviewKind = iota
	mdPreviewTable
	mdPreviewMermaid
	mdPreviewCode
)

type mdTablePreviewHooks struct {
	fileLink     func(string) func()
	codeFileLink func(string) (string, func())
	taskLink     func(taskID string) func()
	pathIsDir    func(string) bool
	webLink      func(string)
}

// mdPreviewState 是窗口级 Markdown 内容放大浮层（表格 / Mermaid 图表 / 代码块），
// 挂在 Domain 1 顶层稳定保留区，仅通过独立 openSig/revSig 刷新，避免触发主界面重建与闪烁。
type mdPreviewState struct {
	open       bool
	kind       mdPreviewKind
	table      mdBlock
	tableHooks mdTablePreviewHooks
	code       string
	lang       string
	diagram    *diagram.Diagram
	showSrc    bool

	// Mermaid 缩放和平移状态（1.0 = 适配视口）
	zoom         float32
	panX, panY   float32
	drag         bool
	lastX, lastY float32

	openSig *ui.Signal[bool]
	revSig  *ui.Signal[uint64]
}

func (st *mdPreviewState) ensureSigs() (*ui.Signal[bool], *ui.Signal[uint64]) {
	if st.openSig == nil {
		st.openSig = ui.NewSignal(st.open)
	}
	if st.revSig == nil {
		st.revSig = ui.NewSignal(uint64(0))
	}
	return st.openSig, st.revSig
}

func (st *mdPreviewState) bump() {
	if st.revSig != nil {
		st.revSig.Update(func(n uint64) uint64 { return n + 1 })
	}
}

func (st *mdPreviewState) resetTransform() {
	st.zoom, st.panX, st.panY, st.drag = 1, 0, 0, false
}

func (a *app) closeMDPreview() {
	if a == nil {
		return
	}
	st := &a.mdPreview
	openSig, revSig := st.openSig, st.revSig
	*st = mdPreviewState{openSig: openSig, revSig: revSig}
	// 仅切 openSig=false 让 DialogBase 直接 popLayer 卸载浮层，不再 bump revSig，
	// 避免关闭瞬间在 refusable 持层期间多跑一轮空面板布局重建导致掉帧卡顿。
	if openSig != nil && openSig.Peek() {
		openSig.Set(false)
	}
}

func (a *app) openMDTablePreview(b mdBlock) {
	a.openMDTablePreviewWith(b, mdTablePreviewHooks{})
}

func (a *app) openMDTablePreviewWith(b mdBlock, hooks mdTablePreviewHooks) {
	if a == nil || len(b.rows) == 0 {
		return
	}
	st := &a.mdPreview
	openSig, revSig := st.ensureSigs()
	// 弹窗内使用独立 mdTableSize，避免和正文中窄容器的 size.avail 互相覆盖。
	cp := b
	cp.size = &mdTableSize{}
	*st = mdPreviewState{
		open:       true,
		kind:       mdPreviewTable,
		table:      cp,
		tableHooks: hooks,
		openSig:    openSig,
		revSig:     revSig,
	}
	openSig.Set(true)
	st.bump()
}

func (a *app) openMDMermaidPreview(code string, d *diagram.Diagram) {
	if a == nil || d == nil {
		return
	}
	st := &a.mdPreview
	openSig, revSig := st.ensureSigs()
	*st = mdPreviewState{
		open:    true,
		kind:    mdPreviewMermaid,
		code:    code,
		diagram: d.CloneView(),
		zoom:    1,
		openSig: openSig,
		revSig:  revSig,
	}
	openSig.Set(true)
	st.bump()
}

func (a *app) openMDCodePreview(code, lang string) {
	if a == nil {
		return
	}
	st := &a.mdPreview
	openSig, revSig := st.ensureSigs()
	*st = mdPreviewState{
		open:    true,
		kind:    mdPreviewCode,
		code:    code,
		lang:    lang,
		openSig: openSig,
		revSig:  revSig,
	}
	openSig.Set(true)
	st.bump()
}

// withMDPreviewHooks 为 mdView 补齐统一的表格 / Mermaid / 代码块 / 内嵌图片放大回调，
// 使 5 家 Agent 活跃对话、历史会话、休眠预览、讨论室与文档阅读器共享同一套放大体验。
func (a *app) withMDPreviewHooks(mv mdView, termID string, cv *sessionCardView) mdView {
	if a == nil {
		return mv
	}
	if mv.openTable == nil {
		hooks := mdTablePreviewHooks{
			fileLink:     mv.fileLink,
			codeFileLink: mv.codeFileLink,
			taskLink:     mv.taskLink,
			pathIsDir:    mv.pathIsDir,
			webLink:      mv.webLink,
		}
		mv.openTable = func(b mdBlock) {
			a.openMDTablePreviewWith(b, hooks)
		}
	}
	if mv.openMermaid == nil {
		mv.openMermaid = a.openMDMermaidPreview
	}
	if mv.openCode == nil {
		mv.openCode = a.openMDCodePreview
	}
	if mv.openImage == nil {
		mv.openImage = func(src ui.ImageSource, label string, info imageInfo, absPath string) {
			var openTab func()
			if absPath != "" {
				openTab = func() { a.openChatFileTab(termID, cv, absPath, 0) }
			}
			a.openInlineImageLightbox(src, label, info, absPath, openTab)
			if termID != "" && a.discView.open {
				a.discView.ownerKey = "term:" + termID
			}
		}
	}
	return mv
}

// mdPreviewDialog 渲染窗口级表格 / Mermaid / 代码块放大浮层（Domain 1 顶层常驻）。
func (a *app) mdPreviewDialog() {
	c := ui.Current()
	st := &a.mdPreview
	openSig, revSig := st.ensureSigs()
	ui.Watch(openSig.Get, func(open, prev bool) {
		if prev && !open && st.open {
			a.closeMDPreview()
		}
	})

	ui.DialogBase(openSig, func(backdrop, panel ui.Element) {
		backdrop.Key("md-preview-backdrop").Style(
			style.Align(style.Center),
			style.Justify(style.Center),
			style.Background(chatOverlayBackdrop),
			style.Padding(24),
		)
		panel.Key("md-preview-panel").Style(
			style.Radius(rCard),
			style.Overflow(style.Clip),
			style.BorderWidth(hairline),
			style.BorderColor(func() style.Color { return colors(currentTheme(c)).line }),
			style.Background(func() style.Color { return colors(currentTheme(c)).card }),
		)
		elevFloat(panel)

		type previewMountKey struct {
			rev    uint64
			theme  *ui.Theme
			locale string
			winW   int
			winH   int
		}
		panel.Children(func() {
			ui.DynamicOn(func() previewMountKey {
				winSz := c.Size().Get()
				return previewMountKey{
					rev:    revSig.Get(),
					theme:  currentTheme(c),
					locale: c.Locale(),
					winW:   int(math.Round(float64(winSz.Width))),
					winH:   int(math.Round(float64(winSz.Height))),
				}
			}, func(k previewMountKey) {
				if !st.open || st.kind == mdPreviewNone {
					return
				}
				t, p := k.theme, colors(k.theme)
				m := locales.In(k.locale)
				winW := max(float32(k.winW), 320)
				winH := max(float32(k.winH), 240)

				switch st.kind {
				case mdPreviewTable:
					w := min(max(winW-64, 320), 1120)
					maxH := max(winH-64, 240)
					copied := ui.NewSignal(false)
					ui.Column().Key("md-prev-tbl").Style(
						style.Width(w),
						style.MaxHeight(maxH),
						style.Background(p.card),
					).Children(func() {
						// 极简纯图标顶栏：左标题，右复制 Markdown + 关闭
						ui.Row().Style(
							style.Height(sz(40)),
							style.NoShrink(true),
							style.Padding(0, 12, 0, 16),
							style.Gap(4),
							style.Align(style.Center),
							style.BorderWidth(0, 0, hairline, 0),
							style.BorderColor(p.line),
						).Children(func() {
							ui.Text(m.MarkdownTableTitle()).Style(
								style.FontSize(fsSmall),
								style.FontWeight(style.Weight(fwMedium)),
								style.TextColor(style.Palette.TextMuted),
							)
							ui.Spacer()
							ui.DynamicOn(copied.Get, func(isCopied bool) {
								ic, tip := iconCopy, m.MarkdownCopyTable()
								if isCopied {
									ic, tip = iconCheck, m.ChatActionCopied()
								}
								btn := iconButtonSized(ic, tip, compactBox(), smallIcon())
								if isCopied {
									btn.Style(style.TextColor(p.sage))
								}
								pressable(btn).Key("md-prev-tbl-copy").OnClick(func() {
									c.WriteClipboard(tableToMarkdown(st.table))
									copied.Set(true)
									c.After(1200*time.Millisecond, func() { copied.Set(false) })
								})
							})
							pressable(iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon())).Key("md-prev-tbl-close").OnClick(func() {
								a.closeMDPreview()
							})
						})
						// 无内层套框，表格直铺到底；点击文件/代码路径/任务芯片跳转前先收起放大浮层，避免遮挡跳转目标。
						ui.ScrollView().Style(
							style.Width(style.Fill),
							style.Shrink(1),
							style.MaxHeight(max(maxH-sz(40), 160)),
							style.Overflow(style.Scroll),
						).Selectable().Children(func() {
							availW := w
							var wrappedFileLink func(string) func()
							if st.tableHooks.fileLink != nil {
								orig := st.tableHooks.fileLink
								wrappedFileLink = func(target string) func() {
									open := orig(target)
									if open == nil {
										return nil
									}
									return func() {
										a.closeMDPreview()
										open()
									}
								}
							}
							var wrappedCodeFileLink func(string) (string, func())
							if st.tableHooks.codeFileLink != nil {
								orig := st.tableHooks.codeFileLink
								wrappedCodeFileLink = func(raw string) (string, func()) {
									path, open := orig(raw)
									if open == nil {
										return path, nil
									}
									return path, func() {
										a.closeMDPreview()
										open()
									}
								}
							}
							var wrappedTaskLink func(string) func()
							if st.tableHooks.taskLink != nil {
								orig := st.tableHooks.taskLink
								wrappedTaskLink = func(taskID string) func() {
									open := orig(taskID)
									if open == nil {
										return nil
									}
									return func() {
										a.closeMDPreview()
										open()
									}
								}
							}
							mdView{
								size:         a.mdSize(),
								thinRule:     true,
								theme:        t,
								msg:          &m,
								fileLink:     wrappedFileLink,
								codeFileLink: wrappedCodeFileLink,
								taskLink:     wrappedTaskLink,
								pathIsDir:    st.tableHooks.pathIsDir,
								webLink:      st.tableHooks.webLink,
								availWidth:   func() float32 { return availW },
							}.tableWith(st.table, false, false)
						})
					})

				case mdPreviewCode:
					w := min(max(winW-64, 320), 1080)
					maxH := max(winH-64, 240)
					copied := ui.NewSignal(false)
					title := cmp.Or(st.lang, m.MarkdownCodeTitle())
					blk := newCodeBlock(st.code, st.lang)
					ui.Column().Key("md-prev-code").Style(
						style.Width(w),
						style.MaxHeight(maxH),
						style.Background(p.card),
					).Children(func() {
						ui.Row().Style(
							style.Height(sz(40)),
							style.NoShrink(true),
							style.Padding(0, 12, 0, 16),
							style.Gap(4),
							style.Align(style.Center),
							style.BorderWidth(0, 0, hairline, 0),
							style.BorderColor(p.line),
						).Children(func() {
							ui.Text(title).Style(
								style.FontSize(fsSmall),
								style.Font(monoFont),
								style.FontWeight(style.Weight(fwMedium)),
								style.TextColor(style.Palette.TextMuted),
							)
							ui.Spacer()
							ui.DynamicOn(copied.Get, func(isCopied bool) {
								ic, tip := iconCopy, m.MarkdownCopyCode()
								if isCopied {
									ic, tip = iconCheck, m.ChatActionCopied()
								}
								btn := iconButtonSized(ic, tip, compactBox(), smallIcon())
								if isCopied {
									btn.Style(style.TextColor(p.sage))
								}
								pressable(btn).Key("md-prev-code-copy").OnClick(func() {
									c.WriteClipboard(st.code)
									copied.Set(true)
									c.After(1200*time.Millisecond, func() { copied.Set(false) })
								})
							})
							pressable(iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon())).Key("md-prev-code-close").OnClick(func() {
								a.closeMDPreview()
							})
						})
						ui.ScrollView().Style(
							style.Width(style.Fill),
							style.Shrink(1),
							style.MaxHeight(max(maxH-sz(40), 160)),
							style.Background(p.code),
							style.Overflow(style.Scroll),
						).Selectable().Children(func() {
							ui.Box().Style(style.Padding(16, 20)).Children(func() {
								mdView{size: a.mdSize(), theme: t, msg: &m}.codeContent(blk)
							})
						})
					})

				case mdPreviewMermaid:
					// 92% × 90% 近全屏画布 + 右上角悬浮缩放/切源码/复制/关闭条
					w := max(float32(math.Round(float64(winW*0.92))), 320)
					h := max(float32(math.Round(float64(winH*0.90))), 260)
					copied := ui.NewSignal(false)
					zoomSig := ui.NewSignal(st.zoom)
					var repaintCanvas func()
					setZoom := func(next float32) {
						next = min(max(next, 0.25), 5.0)
						st.zoom = next
						if next <= 1 {
							st.panX, st.panY = 0, 0
						}
						zoomSig.Set(next)
						if repaintCanvas != nil {
							repaintCanvas()
						}
					}
					resetZoom := func() {
						st.resetTransform()
						zoomSig.Set(1)
						if repaintCanvas != nil {
							repaintCanvas()
						}
					}
					a.bindScopedShortcut("zoomIn", func() { setZoom(st.zoom * 1.25) })
					a.bindScopedShortcut("zoomOut", func() { setZoom(st.zoom / 1.25) })
					a.bindScopedShortcut("zoomReset", resetZoom)

					stage := ui.Box().Key("md-prev-mmd").Style(
						style.Width(w),
						style.Height(h),
						style.Background(p.band),
						style.Overflow(style.Clip),
					)
					stage.Children(func() {
						if st.showSrc {
							blk := newCodeBlock(st.code, "mermaid")
							const mdPreviewSrcPadTop = 56
							ui.ScrollView().Style(
								style.Width(style.Fill),
								style.Height(style.Fill),
								style.Padding(mdPreviewSrcPadTop, 24, 24, 24),
								style.Overflow(style.Scroll),
							).Selectable().Children(func() {
								ui.Box().Style(
									style.Padding(16, 20),
									style.Radius(rControl),
									style.Background(p.code),
									style.BorderWidth(hairline),
									style.BorderColor(p.line),
								).Children(func() {
									mdView{size: a.mdSize(), theme: t, msg: &m}.codeContent(blk)
								})
							})
						} else if st.diagram != nil {
							d := st.diagram
							dw, dh := d.Size()
							dragSig := ui.NewSignal(st.drag)
							canvas := ui.Box().Key("md-prev-mmd-canvas").Style(
								style.Width(style.Fill),
								style.Height(style.Fill),
								style.Dynamic(func() style.Attr {
									if dragSig.Get() {
										return style.Cursor(style.CursorGrabbing)
									}
									return style.Cursor(style.CursorGrab)
								}),
							)
							repaintCanvas = canvas.Repaint
							canvas.OnPinch(func(ev ui.Pinch) {
								if ev.Scale > 0 && ev.Scale != 1 {
									setZoom(st.zoom * ev.Scale)
								}
							})
							canvas.OnScroll(func(ev ui.ScrollEvent) bool {
								if ev.Mods&ui.Cmd != 0 {
									setZoom(st.zoom * float32(math.Exp(float64(-ev.DY)*0.005)))
									return true
								}
								st.panX -= ev.DX
								st.panY -= ev.DY
								canvas.Repaint()
								return true
							})
							canvas.OnPointer(func(ev ui.PointerEvent) {
								switch ev.Kind {
								case ui.PointerPress:
									if ev.Button != 0 {
										return
									}
									if ev.Clicks == 2 {
										if st.zoom == 1 {
											setZoom(1.75)
										} else {
											resetZoom()
										}
										return
									}
									st.drag, st.lastX, st.lastY = true, ev.X, ev.Y
									dragSig.Set(true)
								case ui.PointerMove:
									if !st.drag {
										return
									}
									st.panX += ev.X - st.lastX
									st.panY += ev.Y - st.lastY
									st.lastX, st.lastY = ev.X, ev.Y
									canvas.Repaint()
								case ui.PointerRelease, ui.PointerCancel:
									if st.drag {
										st.drag = false
										dragSig.Set(false)
									}
								}
							})
							canvas.Draw(func(pt *ui.Painter, r ui.Rect) {
								if dw <= 0 || dh <= 0 || r.W <= 0 || r.H <= 0 {
									return
								}
								pad := float32(48)
								fit := min((r.W-2*pad)/dw, (r.H-2*pad)/dh)
								if fit <= 0 {
									fit = 1
								}
								scale := fit * zoomSig.Peek()
								rw, rh := dw*scale, dh*scale
								dst := ui.Rect{
									X: r.X + (r.W-rw)/2 + st.panX,
									Y: r.Y + (r.H-rh)/2 + st.panY,
									W: rw,
									H: rh,
								}
								pt.Clip(r, 0, func() {
									d.Draw(pt, dst)
								})
							})
							ui.Watch(zoomSig.Get, func(_, _ float32) {
								canvas.Repaint()
							})
						}

						// 右上角极简缩放与操作浮条
						ui.Row().Style(
							style.Position(style.Absolute),
							style.Top(12),
							style.Right(12),
							style.Padding(4, 6),
							style.Gap(2),
							style.Radius(rControl),
							style.Align(style.Center),
							style.Background(p.card),
							style.BorderWidth(hairline),
							style.BorderColor(p.line),
						).Children(func() {
							if !st.showSrc {
								pressable(iconButtonSized(iconZoomOut, m.ImagesZoomOut(), compactBox(), smallIcon())).Key("mmd-zoom-out").OnClick(func() {
									setZoom(st.zoom / 1.25)
								})
								ui.Text(func() string {
									return fmt.Sprintf("%d%%", int(math.Round(float64(zoomSig.Get()*100))))
								}).Style(
									style.MinWidth(42),
									style.TextAlign(style.Center),
									style.FontSize(fsSmall),
									style.FontFeatures("tnum"),
									style.TextColor(style.Palette.TextMuted),
								)
								pressable(iconButtonSized(iconZoomIn, m.ImagesZoomIn(), compactBox(), smallIcon())).Key("mmd-zoom-in").OnClick(func() {
									setZoom(st.zoom * 1.25)
								})
								pressable(iconButtonSized(iconRefresh, m.ImagesZoomReset(), compactBox(), smallIcon())).Key("mmd-zoom-reset").OnClick(func() {
									resetZoom()
								})
								ui.Box().Style(style.Width(hairline), style.Height(14), style.Margin(0, 4), style.Background(p.line))
							}
							srcIcon, srcTip := iconCode, m.FilesViewSource()
							if st.showSrc {
								srcIcon, srcTip = iconEye, m.MarkdownViewDiagram()
							}
							pressable(iconButtonSized(srcIcon, srcTip, compactBox(), smallIcon())).Key("mmd-src-toggle").OnClick(func() {
								st.showSrc = !st.showSrc
								st.bump()
							})
							ui.DynamicOn(copied.Get, func(isCopied bool) {
								ic, tip := iconCopy, m.MarkdownCopyCode()
								if isCopied {
									ic, tip = iconCheck, m.ChatActionCopied()
								}
								btn := iconButtonSized(ic, tip, compactBox(), smallIcon())
								if isCopied {
									btn.Style(style.TextColor(p.sage))
								}
								pressable(btn).Key("mmd-copy").OnClick(func() {
									c.WriteClipboard(st.code)
									copied.Set(true)
									c.After(1200*time.Millisecond, func() { copied.Set(false) })
								})
							})
							ui.Box().Style(style.Width(hairline), style.Height(14), style.Margin(0, 4), style.Background(p.line))
							pressable(iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon())).Key("mmd-close").OnClick(func() {
								a.closeMDPreview()
							})
						})

						// 底部极简浮标
						ui.Row().Style(
							style.Position(style.Absolute),
							style.Bottom(12),
							style.Left(14),
							style.Padding(4, 12),
							style.Gap(8),
							style.Radius(rPill),
							style.Align(style.Center),
							style.Background(p.card),
							style.BorderWidth(hairline),
							style.BorderColor(p.line),
						).Children(func() {
							smallText(m.MarkdownMermaidLabel(), style.Palette.TextMuted)
						})
					})
				}
			})
		})
	})
}
