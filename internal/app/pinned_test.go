package app

import (
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestNavigationMigration(t *testing.T) {
	s := uiState{TopTiles: []string{historyBoardID, "w1", discBoardID, taskBoardID, "gone", "w1", mobileBoardID}}
	migrateNavigation(&s)
	if !slices.Equal(s.NavigationOrder, []string{historyBoardID, taskBoardID, mobileBoardID}) || !slices.Equal(s.PinnedWorkspaces, []string{"w1", "gone"}) || s.TopTiles != nil {
		t.Fatalf("migration: %+v", s)
	}
	migrateNavigation(&s)
	if !slices.Equal(s.PinnedWorkspaces, []string{"w1", "gone"}) {
		t.Fatal("migration repeated")
	}
	// 旧版本留存在 NavigationOrder 里的 "discussions" 应自动清理
	legacy := uiState{NavigationOrder: []string{discBoardID, taskBoardID, historyBoardID}}
	migrateNavigation(&legacy)
	if !slices.Equal(legacy.NavigationOrder, []string{taskBoardID, historyBoardID}) {
		t.Fatalf("legacy discussions not pruned: %+v", legacy.NavigationOrder)
	}
}

func TestChatNavigation(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	a.state.NavigationOrder = []string{"chat", discBoardID, taskBoardID}
	w := &a.workspaces[0]
	a.chatDir = w.Path
	a.selected = "w6"
	tt := newTester(a.build, 1200, 1400)
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("聊天"); ok {
		t.Fatal("legacy chat navigation tile still rendered")
	}
	if err := tt.Click("草稿"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if a.selected != w.ID || !a.workspaceModule() {
		t.Fatalf("drafts selected=%q workspaceModule=%v", a.selected, a.workspaceModule())
	}
	if err := tt.Click("历史"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("工作区"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.selected != w.ID {
		t.Fatalf("returning to workspaces selected=%q, want %q", a.selected, w.ID)
	}
}

func TestWorkspaceSidebarHasNoPinnedSection(t *testing.T) {
	a := previewApp(t)
	a.state.PinnedWorkspaces = []string{a.workspaces[0].ID, "w6"}
	tt := newTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { a.sidebar(c) })
	}, 320, 760)
	tt.Frame()
	if _, ok := tt.Find("固定"); ok {
		t.Fatal("pinned section still shown")
	}
	if _, ok := tt.Find("项目"); !ok {
		t.Fatal("project tree missing")
	}
	if _, ok := tt.Find("固定到顶部"); ok {
		t.Fatal("pin action still shown")
	}
}
