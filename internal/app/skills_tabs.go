package app

import (
	"path/filepath"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/skills"
)

// 技能名称固定在标签栏开头，点它回到该技能详情。文件多时只滚动文件标签，右侧面板开关留在滚动区外。
func (a *app) skillTabs(sk skills.Skill) {
	c := ui.Current()
	r, m := &a.skills.reader, L()
	detail := documentTabRow(sk.Name, r.doc == nil).Key("skill-tab-detail:"+sk.Dir).
		Role(ui.RoleTab).Checked(r.doc == nil).Style(s.AlignSelf(s.Center), s.Padding(0, 8), s.MinWidth(0), s.NoShrink(false), s.Shrink(0.1)).Tooltip(sk.Name)
	detail.Children(func() {
		tabText(ui.Text(sk.Name).Style(s.FontSize(fsSmall), s.SingleLine(true), s.MaxWidth(sz(220)), s.MinWidth(0), s.Shrink(1)), r.doc == nil)
	})
	detail.OnClick(func() {
		a.selectSkillDetail(sk)
		a.markDirty()
	})
	docs := r.tabs[sk.Dir]
	if len(docs) == 0 {
		return
	}
	names := make(map[string]int, len(docs))
	for _, d := range docs {
		names[d.name(m)]++
	}
	scroll := r.tabScroll(sk.Dir)
	strip := fadeHorizontalEdges(
		ui.ScrollView().Style(s.Direction(s.Horizontal), s.Overflow(s.ScrollX), s.Shrink(1), s.MinWidth(0), s.Height(sz(28)), s.AlignSelf(s.Center)).Key("skill-tabs:"+sk.Dir).TrackScroll(scroll).
			Scrollbars(false),
		scroll, colors(currentTheme(c)).band,
	)
	var activeRow ui.Element
	strip.Children(func() {
		ui.Row().Style(s.Gap(2), s.Align(s.Center), s.NoShrink(true)).Children(func() {
			for _, d := range docs {
				doc := d
				active := doc == r.doc
				path, _ := filepath.Rel(sk.Dir, doc.path)
				row := a.documentTab(doc, docDetail(m, doc, names), path, active, func() {
					a.closeSkillDocument(doc.path)
					a.markDirty()
				})
				row.Key("skill-tab:" + doc.path).Role(ui.RoleTab).Checked(active)
				if active {
					activeRow = row
				}
				row.OnPointer(func(ev ui.PointerEvent) {
					if ev.Kind == ui.PointerPress && ev.Button == 2 {
						a.closeSkillDocument(doc.path)
						a.markDirty()
					}
				})
				row.OnClick(func() {
					a.selectSkillDocument(sk, doc.path)
				})
			}
		})
	})
	stripSize := strip.Size()
	if r.reveal && activeRow != (ui.Element{}) && r.stripWidth > 0 {
		activeRow.ScrollIntoView(ui.ScrollIntoViewOptions{})
		r.reveal = false
	}
	ui.Watch(func() float32 { return stripSize.Get().Width }, func(w, _ float32) {
		if w <= 0 {
			return
		}
		if r.stripWidth != w {
			r.stripWidth, r.reveal = w, true
		}
		if r.reveal && activeRow != (ui.Element{}) {
			activeRow.ScrollIntoView(ui.ScrollIntoViewOptions{})
			r.reveal = false
		}
	})
}
