package app

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/png"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/media"
	"posse/internal/projicon"
	"posse/internal/winkfold"
	"posse/locales"
)

// projectIcon 是侧栏项目行自定义的图标，存在 $POSSE_HOME/project-icons（不放 ui.json：手机也要显示，由常驻进程读）。
type projectIcon = projicon.Icon

// projectIconPx 是导入图片缩到的最大边长：图标最大一档在 2 倍屏上也够清楚，手机拉一张也不费事。
const projectIconPx = 96

func projectIconDir(home string) string { return projicon.Dir(home) }

// projectGlyph 画项目行首的图标：优先文字/Emoji、自定义图片、选中的内置 Winkfold 头像，
// 普通项目未自定义时按项目 ID 确定性分配内置 Winkfold 头像，草稿项目退回 def。
func (a *app) projectGlyph(projectID string, pi projectIcon, def *ui.SVG) {
	c := ui.Current()
	if pi.Text != "" {
		size := smallIcon()
		// 一两个字放不进图标的方块时按比例缩小，不挤到旁边的名字上
		// TODO(mygo 1.0): c.MeasureText is gone: lay the text out with ui.ShapeText, or its spans with ui.ShapeRichText, and read its Width and Height
		if w, _ := c.MeasureText(0, ui.Span{Text: pi.Text, Style: s.FontSize(size)}); w > iconSize {
			size *= iconSize / w
		}
		ui.Box().Style(s.Width(iconSize), s.Height(iconSize), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true)).Children(func() {
			ui.Text(pi.Text).Style(s.FontSize(size), s.TextColor(s.Palette.Accent), s.SingleLine(true))
		})
		return
	}
	if pi.Image != "" {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if img := a.projectIconImage(pi.Image); img != nil {
			ui.Image(img).Fit(ui.Contain).Style(s.Width(iconSize), s.Height(iconSize), s.Radius(rSmall), s.NoShrink(true))
			return
		}
	}
	if it, ok := winkfold.ParseRef(pi.Avatar); ok {
		winkfoldAvatarImage(it, iconSize, rSmall)
		return
	}
	if projectID != "" && !a.isChatProject(projectID) {
		winkfoldAvatarImage(winkfold.Default(winkfold.DefaultPackProject, projectID), iconSize, rSmall)
		return
	}
	ui.Icon(def).Style(s.FontSize(iconSize), s.TextColor(s.Palette.Accent), s.NoShrink(true))
}

// projectIconImage 读出导入过的图标图片。文件名每次导入都不同，按文件名缓存，读不了的也记下，不每帧再读。
func (a *app) projectIconImage(name string) ui.ImageSource {
	if img, ok := a.projIconCache[name]; ok {
		return img
	}
	if a.projIconCache == nil {
		a.projIconCache = map[string]ui.ImageSource{}
	}
	var img ui.ImageSource
	if data, err := os.ReadFile(filepath.Join(projectIconDir(a.home), name)); err == nil {
		if bm, err := ui.DecodeBitmap(data); err == nil {
			img = bm
		}
	}
	a.projIconCache[name] = img
	return img
}

// importProjectIcon 把选的图片缩到 projectIconPx 存成 PNG，放进 $POSSE_HOME/project-icons：
// 原文件之后挪走、删掉都不影响图标。SVG 也画成 PNG，手机不用会画 SVG。返回存下的文件名。
func importProjectIcon(home, projectID, src string) (string, error) {
	return importIconPNG(projectIconDir(home), projectID, src)
}

func importIconPNG(dir, prefix, src string) (string, error) {
	data, err := os.ReadFile(src)
	if err != nil {
		return "", err
	}
	var img image.Image
	if strings.EqualFold(filepath.Ext(src), ".svg") {
		svg, err := ui.ParseSVG(data)
		if err != nil {
			return "", &iconReadError{svg: true, err: err}
		}
		img = rasterSVG(svg, projectIconPx)
	} else {
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return "", &iconReadError{err: err}
		}
		// 长边缩到 projectIconPx：media 按宽度缩，竖图换算成对应的宽度
		width := cfg.Width
		if long := max(cfg.Width, cfg.Height); long > projectIconPx {
			width = max(cfg.Width*projectIconPx/long, 1)
		}
		if img, _, err = media.ScaledImageBytes(data, width); err != nil {
			return "", &iconReadError{err: err}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	name := fmt.Sprintf("%s-%d.png", prefix, time.Now().UnixNano())
	if err := os.WriteFile(filepath.Join(dir, name), buf.Bytes(), 0o644); err != nil {
		return "", err
	}
	return name, nil
}

// rasterSVG 把 SVG 画成 px×px 带透明的图：离屏渲染总有不透明的底，分别垫黑底、白底各画一遍，
// 按两遍的差反推每个像素的透明度和颜色。
func rasterSVG(svg *ui.SVG, px int) *image.NRGBA {
	render := func(bg s.Color) *image.RGBA {
		return ui.Render(func() {
			ui.Box().Style(s.Width(float32(px)), s.Height(float32(px)), s.Background(bg)).Children(func() {
				ui.Image(svg).Fit(ui.Contain).Style(s.Width(float32(px)), s.Height(float32(px)))
			})
		}, px, px, 1)
	}
	// TODO(mygo 1.0): style.Color{…} literals are ignored by style attributes in 1.0 (unexported set flag): use s.RGB, s.RGBA or s.Hex
	black, white := render(s.Color{A: 255}), render(s.Color{R: 255, G: 255, B: 255, A: 255})
	out := image.NewNRGBA(image.Rect(0, 0, px, px))
	for i := 0; i+3 < len(out.Pix) && i+3 < len(black.Pix); i += 4 {
		k, w := black.Pix[i:i+3], white.Pix[i:i+3]
		// 透明度 = 1 - (白底 - 黑底)，三个通道取平均
		d := (int(w[0]) - int(k[0]) + int(w[1]) - int(k[1]) + int(w[2]) - int(k[2])) / 3
		a := min(max(255-d, 0), 255)
		if a == 0 {
			continue
		}
		for j := range 3 {
			out.Pix[i+j] = uint8(min(int(k[j])*255/a, 255))
		}
		out.Pix[i+3] = uint8(a)
	}
	return out
}

// iconEditor 是"更换图标"对话框的状态。text、image、avatar 分开记：写了字时用字，
// 字删空了回到图片或内置头像，只有"恢复默认"才全部清掉。
type iconEditor struct {
	open    bool
	project project
	text    string
	image   string // 存着的或刚导入的图片
	avatar  string // 选中的内置 Winkfold 头像引用
	picker  winkfoldPickerState
	picking bool
}

// draft 是对话框里现在的图标。
func (e *iconEditor) draft() projectIcon {
	if t := strings.TrimSpace(e.text); t != "" {
		return projectIcon{Text: t}
	}
	if e.image != "" {
		return projectIcon{Image: e.image}
	}
	return projectIcon{Avatar: e.avatar}
}

// iconReadError 是选的文件读不出图片：说明由界面按语言写（iconErrorText）。
type iconReadError struct {
	svg bool
	err error
}

func (e *iconReadError) Error() string { return "can't read image: " + e.err.Error() }
func (e *iconReadError) Unwrap() error { return e.err }

// iconErrorText 是导入图标失败时错误条上的话。
func iconErrorText(m locales.Messages, err error) string {
	var re *iconReadError
	switch {
	case errors.As(err, &re) && re.svg:
		return m.ProjectIconImportError(m.ProjectIconBadSvg(errtext.Text(re.err)))
	case errors.As(err, &re):
		return m.ProjectIconImportError(m.ProjectIconBadImage(errtext.Text(re.err)))
	}
	return m.ProjectIconImportError(errtext.Text(err))
}

// editProjectIcon 打开项目 p 的图标对话框。
func (a *app) editProjectIcon(p project) {
	cur := a.projIcons[p.ID]
	a.iconEdit = iconEditor{open: true, project: p, text: cur.Text, image: cur.Image, avatar: cur.Avatar}
}

// pickProjectIcon 让用户选一张图片导入成草稿；在后台调用，系统对话框会等用户选完。
func (a *app) pickProjectIcon(m locales.Messages, p project, displayName string) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: a.win, Title: m.ProjectIconPickTitle(displayName), ButtonLabel: m.ProjectIconPickButton(),
		DefaultPath: p.Path, Filters: []mygo.FileFilter{{Name: m.ProjectIconImages(), Extensions: []string{"png", "jpg", "jpeg", "gif", "webp", "svg"}}}})
	var name string
	if err == nil && len(paths) > 0 {
		name, err = importProjectIcon(a.home, p.ID, paths[0])
	}
	a.win.Update(func() {
		e := &a.iconEdit
		e.picking = false
		switch {
		case err != nil:
			a.err = iconErrorText(m, err)
		case name != "" && e.open && e.project.ID == p.ID:
			a.dropIconFile(e.image, e.project.ID)
			e.image, e.text, e.avatar = name, "", ""
		case name != "":
			os.Remove(filepath.Join(projectIconDir(a.home), name))
		}
	})
}

// dropIconFile 删掉不再用的图标图片：对话框里换掉、没用上的，存着的那张不删。
func (a *app) dropIconFile(name, projectID string) {
	if name == "" || a.projIcons[projectID].Image == name {
		return
	}
	os.Remove(filepath.Join(projectIconDir(a.home), name))
	delete(a.projIconCache, name)
}

// setProjectIcon 存下项目的图标，pi 为空时恢复默认；换掉的图片一并删掉。
func (a *app) setProjectIcon(projectID string, pi projectIcon) {
	old := a.projIcons[projectID]
	if pi == (projectIcon{}) {
		delete(a.projIcons, projectID)
	} else {
		if a.projIcons == nil {
			a.projIcons = map[string]projectIcon{}
		}
		a.projIcons[projectID] = pi
	}
	if old.Image != "" && old.Image != pi.Image {
		os.Remove(filepath.Join(projectIconDir(a.home), old.Image))
		delete(a.projIconCache, old.Image)
	}
	a.saveProjectIcons()
}

// saveProjectIcons 写下图标。文件只有几百字节，在主线程上直接写：放进协程的话，
// 连着改两次时后写完的可能是旧的那份。
func (a *app) saveProjectIcons() {
	if a.home == "" {
		return
	}
	if err := projicon.Save(a.home, a.projIcons); err != nil {
		log.Printf("save project icons: %v", err)
	}
}

// pruneProjectIcons 在每次轮询拿到项目列表后调用：项目不在了（窗口、CLI、agent 移除的都算），
// 它的图标和图片一并删掉。
func (a *app) pruneProjectIcons(ps []project) {
	for id := range a.projIcons {
		if !slices.ContainsFunc(ps, func(p project) bool { return p.ID == id }) {
			a.setProjectIcon(id, projectIcon{})
		}
	}
}

// projectIconDialog 是右键项目或草稿行"更换图标…"打开的对话框：填文字或 emoji、选一张图片，或恢复默认图标。
func (a *app) projectIconDialog() {
	c := ui.Current()
	e := &a.iconEdit
	if !e.open {
		return
	}
	t, m := c.Theme(), L()
	displayName := a.projectTitle(m, e.project)
	defaultIcon := a.projectDefaultIcon(e.project.ID)
	cancel := func() {
		e.open = false
		a.dropIconFile(e.image, e.project.ID)
	}
	if !a.request().canWrite() {
		cancel()
		return
	}
	open := true
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&open, func() {
		ui.Column().Style(s.Width(420), s.Gap(12)).Children(func() {
			titleText(m.ProjectIconTitle(), fsTitle)
			curRef := ""
			if strings.TrimSpace(e.text) == "" && e.image == "" {
				curRef = e.avatar
			}
			// 照侧栏项目行的样子预览（点击预览行同样可展开/收起内置头像）
			// TODO(mygo 1.0): .Background(colors(t).fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			previewRow := ui.Row().Key("proj-icon-preview").Style(s.Height(sz(32)), s.Padding(0, navPad), s.Gap(8), s.Radius(rControl), s.Background(colors(t).fill), s.Align(s.Center)).Role(ui.RoleButton).Label(m.AvatarPresetChoose()).Tooltip(m.AvatarPresetChoose())
			previewRow.Children(func() {
				a.projectGlyph(e.project.ID, e.draft(), defaultIcon)
				ui.Text(displayName).Style(s.FontSize(fsBody), s.SingleLine(true))
			})
			pressable(previewRow).OnClick(func() {
				e.picker.toggle(curRef, winkfold.DefaultPackProject)
			})
			// TODO(mygo 1.0): Submitted() is gone: run the code in .OnSubmit(func() { … })
			submitted := fieldInput(&e.text, m.ProjectIconTextPlaceholder()).AutoFocus().Submitted()
			pickLabel := m.ProjectIconChooseImage()
			if e.picking {
				pickLabel = m.ProjectIconChoosing()
			}
			winkfoldActionBar(winkfoldActionOpts{
				key:         "proj-icon",
				picker:      &e.picker,
				currentRef:  curRef,
				defaultPack: winkfold.DefaultPackProject,
				pickLabel:   pickLabel,
				picking:     e.picking,
				hasCustom:   e.draft() != (projectIcon{}),
				resetLabel:  m.CommonResetToDefault(),
				onRandom: func(ref string) {
					a.dropIconFile(e.image, e.project.ID)
					e.image, e.text = "", ""
					e.avatar = ref
				},
				onPickImage: func() {
					e.picking = true
					go a.pickProjectIcon(m, e.project, displayName)
				},
				onReset: func() {
					a.dropIconFile(e.image, e.project.ID)
					e.image, e.text, e.avatar = "", "", ""
				},
			})
			winkfoldPickerPanel("proj-icon-wf", &e.picker, curRef, winkfold.DefaultPackProject, false, func(ref string) {
				a.dropIconFile(e.image, e.project.ID)
				e.image, e.text = "", ""
				e.avatar = ref
			})
			ui.Text(m.ProjectIconCopyNote()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
			ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Padding(8, 0, 0, 0)).Children(func() {
				pressable(textButton(m.CommonCancel())).OnClick(func() {
					cancel()
				})
				// TODO(mygo 1.0): this handler changes submitted, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				pressable(accentButton(m.ProjectIconDone())).OnClick(func() {
					submitted = true
				})
			})
			if submitted {
				e.open = false
				pi := e.draft()
				// 写了字时没用上的新图片删掉；存着的那张由 setProjectIcon 删
				if pi.Image != e.image {
					a.dropIconFile(e.image, e.project.ID)
				}
				a.setProjectIcon(e.project.ID, pi)
			}
		})
	})
	if !open && e.open {
		cancel()
	}
}

func (a *app) projectByID(id string) *project {
	for i := range a.projects {
		if a.projects[i].ID == id {
			return &a.projects[i]
		}
	}
	return nil
}
