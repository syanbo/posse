package app

import (
	"path/filepath"

	"github.com/egoist/mygo/ui"

	"posse/internal/skills"
)

// 技能名称固定在标签栏开头，点它回到该技能详情。文件多时只滚动文件标签，右侧面板开关留在滚动区外。
func (a *app) skillTabs(c *ui.Context, sk skills.Skill) {
	r, m := &a.skills.reader, L(c)
	detail := documentTabRow(c.Key("skill-detail-tab"), sk.Name, r.doc == nil).
		Role(ui.RoleTab).Checked(r.doc == nil).AlignSelf(ui.Center).
		Padding(0, 8).Tooltip(sk.Name).MinWidth(0).Shrink(0.1)
	detail.Children(func() {
		tabText(c, ui.Text(c, sk.Name).FontSize(fsSmall).SingleLine().MaxWidth(sz(220)).MinWidth(0).Shrink(1), r.doc == nil)
	})
	if detail.Clicked() {
		a.selectSkillDetail(sk)
	}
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
		ui.ScrollHorizontal(c.Key("skill-tabs:"+sk.Dir)).TrackScroll(scroll).Shrink(1).MinWidth(0).
			Height(sz(28)).AlignSelf(ui.Center).Scrollbars(false),
		scroll, colors(c.Theme()).band,
	)
	if w := strip.Bounds().W; r.stripWidth != w {
		r.stripWidth, r.reveal = w, true
	}
	var open, closePath string
	strip.Children(func() {
		ui.Row(c).Gap(2).AlignItems(ui.Center).Children(func() {
			for _, d := range docs {
				active := d == r.doc
				path, _ := filepath.Rel(sk.Dir, d.path)
				row, closed := a.documentTab(c.Key(d.path), d, docDetail(m, d, names), path, active)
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
