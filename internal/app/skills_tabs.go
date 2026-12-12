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
	// TODO(mygo 1.0): documentTabRow no longer takes a context: give the key to the element it makes with .Key
	detail := documentTabRow(sk.Name, r.doc == nil).
		Role(ui.RoleTab).Checked(r.doc == nil).Style(s.AlignSelf(s.Center), s.Padding(0, 8), s.MinWidth(0), s.Shrink(0.1)).Tooltip(sk.Name)
	detail.Children(func() {
		tabText(ui.Text(sk.Name).Style(s.FontSize(fsSmall), s.SingleLine(true), s.MaxWidth(sz(220)), s.MinWidth(0), s.Shrink(1)), r.doc == nil)
	})
	detail.OnClick(func() {
		a.selectSkillDetail(sk)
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
		scroll, colors(c.Theme()).band,
	)
	if w := strip.Bounds().W; r.stripWidth != w {
		r.stripWidth, r.reveal = w, true
	}
	var open, closePath string
	strip.Children(func() {
		ui.Row().Style(s.Gap(2), s.Align(s.Center)).Children(func() {
			for _, d := range docs {
				active := d == r.doc
				path, _ := filepath.Rel(sk.Dir, d.path)
				// TODO(mygo 1.0): documentTab no longer takes a context: give the key to the element it makes with .Key
				row, closed := a.documentTab(d, docDetail(m, d, names), path, active)
				row.Role(ui.RoleTab).Checked(active)
				if active && r.reveal {
					row.ScrollIntoView()
					r.reveal = false
				}
				if closed || row.MiddleClicked() {
					closePath = d.path
				} else if row.Clicked() {
					open = d.path
				}
			}
		})
	})
	if closePath != "" {
		a.closeSkillDocument(closePath)
	} else if open != "" {
		a.selectSkillDocument(sk, open)
	}
}
