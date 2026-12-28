package app

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"posse/internal/files"
	"posse/internal/history"
	"posse/internal/lark"
	"posse/internal/store"
	"posse/locales"
)

// TestLarkChatEditorScrollbarEdgeAligned 验证「编辑群分身」弹窗的滚动条贴在弹窗外框右边缘，
// 落在 dialogPad(20px) 留白区而不贴压表单控件，且表单内容仍与标题栏、底栏左右对齐。
func TestLarkChatEditorScrollbarEdgeAligned(t *testing.T) {
	a := previewApp(t)
	a.openRolesWindowToLark("lbot_keke")
	a.roles.loaded = true
	a.roles.list = []store.Bot{
		{ID: "r_mark", Name: "猎荒者 · 马克", Agent: "claude", Model: "claude-opus", Permission: store.BotPermAsk, Color: 0},
	}
	senders := []lark.ChatSender{
		{ID: "cli_triage_5013", Name: "报障归纳", SenderType: "app"},
		{ID: "cli_bitable_900b", Name: "多维表格助手", SenderType: "app"},
	}
	for i := 1; i <= 22; i++ {
		senders = append(senders, lark.ChatSender{
			ID:         fmt.Sprintf("ou_member_%02d", i),
			Name:       fmt.Sprintf("成员%02d", i),
			SenderType: "user",
		})
	}
	a.lark = larkUIState{
		loaded:        true,
		selectedBotID: "lbot_keke",
		bots: []lark.BotConfig{{
			ID:                "lbot_keke",
			Name:              "Keke",
			Profile:           "cli_a945f8f32b38dcd4",
			Enabled:           true,
			TargetBotID:       "r_mark",
			WorkspaceID:       "w1",
			TriggerPolicy:     lark.TriggerGroup,
			GroupContextCount: 0,
		}},
		chatEditing:       true,
		chatEditOriginTab: 1,
		chatBotID:         "lbot_keke",
		chatSendersBotID:  "lbot_keke",
		chatSendersChatID: "oc_triage_1",
		chatSendersLoaded: true,
		chatSenders:       senders,
		chatDraft: lark.ChatOverride{
			ChatID:             "oc_triage_1",
			Name:               "报障排查",
			TargetBotID:        "r_mark",
			WorkspaceID:        "w1",
			TriggerPolicy:      lark.TriggerGroup,
			NoMention:          true,
			NoMentionPolicy:    lark.NoMentionAllowlist,
			NoMentionAllowlist: []string{"cli_triage_5013", "cli_bitable_900b"},
		},
	}

	// 窗口高度控制在 620，使编辑群分身表单必然溢出出现垂直滚动条
	tt := newRolesPreviewTesterSize(a, true, 1024, 620)
	tt.SetLocale("zh-Hans")
	tt.SetPreferences(ui.Preferences{AlwaysShowScrollbars: true})
	tt.Frame()
	tt.Frame()

	if a.lark.chatScroll == nil || a.lark.chatScroll.MaxY() <= 0 {
		t.Fatalf("expected lark chat editor to overflow vertically, got scroll=%v", a.lark.chatScroll)
	}

	saveBtn, ok := tt.Find("保存")
	if !ok {
		t.Fatal("missing 保存 button")
	}
	allowSeg, ok := tt.Find("仅指定白名单")
	if !ok {
		t.Fatal("missing 仅指定白名单 segment")
	}
	titleLbl, ok := tt.Find("编辑群分身")
	if !ok {
		t.Fatal("missing 编辑群分身 title")
	}
	nameLbl, ok := tt.Find("显示名称")
	if !ok {
		t.Fatal("missing 显示名称 label")
	}

	// 表单左右边缘应与顶部标题栏和底部操作栏严格对齐（允许 1~2px 控件内边距差）
	if diff := nameLbl.X - titleLbl.X; diff < -2 || diff > 2 {
		t.Fatalf("form left edge not aligned with title: nameLbl.X=%g titleLbl.X=%g", nameLbl.X, titleLbl.X)
	}
	contentRight := saveBtn.X + saveBtn.W
	if diff := (allowSeg.X + allowSeg.W) - contentRight; diff < -6 || diff > 2 {
		t.Fatalf("form right edge not aligned with dialog footer: allowSegRight=%g footerRight=%g", allowSeg.X+allowSeg.W, contentRight)
	}

	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "lark-chat-editor-scrollbar-dark.png")
	}

	// 滚动条应落在弹窗最右边缘内侧（contentRight + dialogPad 处往左约 3..9px）
	barX := contentRight + dialogPad - 5
	barY := allowSeg.Y
	tt.MoveTo(ui.Point{X: barX, Y: barY})
	tt.Frame()
	tt.Press(ui.Point{X: barX, Y: barY}, 0)
	tt.MoveTo(ui.Point{X: barX, Y: barY + 140})
	tt.Release(ui.Point{X: barX, Y: barY + 140})
	tt.Frame()
	if got := a.lark.chatScroll.Y(); got <= 10 {
		t.Fatalf("dragging dialog right-edge scrollbar at x=%g did not scroll form: scrollY=%g maxY=%g", barX, got, a.lark.chatScroll.MaxY())
	}
}

// TestDialogsScrollbarEdgeAligned 抽检多类弹窗（预览文本、候选列表、工作区列表、主题选择），
// 验证滚动条均贴在弹窗外框右缘（contentRight + dialogPad 内侧）且可拖动。
func TestDialogsScrollbarEdgeAligned(t *testing.T) {
	t.Run("memoryPreviewDialog", func(t *testing.T) {
		a := previewApp(t)
		var lines []string
		for i := 1; i <= 45; i++ {
			lines = append(lines, fmt.Sprintf("Line %02d: memory preview line long enough to verify right edge spacing without scrollbar overlap.", i))
		}
		a.memPreview = memoryPreviewView{
			open:    true,
			title:   "MEMORY.md",
			content: strings.Join(lines, "\n"),
		}
		tt := newTester(func() { a.memoryPreviewDialog() }, 800, 680)
		tt.SetDark(true)
		tt.SetLocale("zh-Hans")
		tt.SetPreferences(ui.Preferences{AlwaysShowScrollbars: true})
		tt.Frame()
		tt.Frame()

		if a.memPreview.scroll.MaxY() <= 0 {
			t.Fatalf("expected memory preview to overflow, maxY=%g", a.memPreview.scroll.MaxY())
		}
		copyBtn, ok := tt.Find("复制")
		if !ok {
			t.Fatal("missing 复制 button")
		}
		titleRect, ok := tt.Find("MEMORY.md")
		if !ok {
			t.Fatal("missing MEMORY.md title")
		}
		contentRight := copyBtn.X + copyBtn.W
		if os.Getenv("POSSE_PREVIEW_DIR") != "" {
			savePNG(t, tt, "memory-preview-scrollbar-dark.png")
		}
		barX := contentRight + dialogPad - 5
		barY := titleRect.Y + titleRect.H + 60
		tt.Press(ui.Point{X: barX, Y: barY}, 0)
		tt.MoveTo(ui.Point{X: barX, Y: barY + 160})
		tt.Release(ui.Point{X: barX, Y: barY + 160})
		tt.Frame()
		if got := a.memPreview.scroll.Y(); got <= 10 {
			t.Fatalf("dragging memoryPreviewDialog edge scrollbar at x=%g failed: Y=%g maxY=%g", barX, got, a.memPreview.scroll.MaxY())
		}
	})

	t.Run("historyResumeDialog", func(t *testing.T) {
		a := previewApp(t)
		for i := 1; i <= 20; i++ {
			a.workspaces = append(a.workspaces, workspace{
				ID:   fmt.Sprintf("ws-%02d", i),
				Name: fmt.Sprintf("Workspace %02d", i),
				Path: fmt.Sprintf("/Users/demo/projects/workspace-%02d", i),
			})
		}
		a.history.resumePicker = &historyResumePicker{
			session: history.Session{ID: "s1"},
			request: a.request(),
		}
		tt := newTester(func() { a.historyResumeDialog() }, 800, 680)
		tt.SetDark(true)
		tt.SetLocale("zh-Hans")
		tt.SetPreferences(ui.Preferences{AlwaysShowScrollbars: true})
		tt.Frame()
		tt.Frame()

		p := a.history.resumePicker
		if p.scroll == nil || p.scroll.MaxY() <= 0 {
			t.Fatalf("expected history resume dialog to overflow, scroll=%v", p.scroll)
		}
		cancelBtn, ok := tt.Find("取消")
		if !ok {
			t.Fatal("missing 取消 button")
		}
		titleRect, ok := tt.Find(locales.In("zh-Hans").HistoryChooseWorkspace())
		if !ok {
			t.Fatal("missing dialog title")
		}
		contentRight := cancelBtn.X + cancelBtn.W
		if os.Getenv("POSSE_PREVIEW_DIR") != "" {
			savePNG(t, tt, "history-resume-scrollbar-dark.png")
		}
		barX := contentRight + dialogPad - 5
		barY := titleRect.Y + titleRect.H + 60
		tt.Press(ui.Point{X: barX, Y: barY}, 0)
		tt.MoveTo(ui.Point{X: barX, Y: barY + 160})
		tt.Release(ui.Point{X: barX, Y: barY + 160})
		tt.Frame()
		if got := p.scroll.Y(); got <= 10 {
			t.Fatalf("dragging historyResumeDialog edge scrollbar at x=%g failed: Y=%g maxY=%g", barX, got, p.scroll.MaxY())
		}
	})

	t.Run("defDialog", func(t *testing.T) {
		a := previewApp(t)
		var defs []files.Definition
		for i := 1; i <= 24; i++ {
			defs = append(defs, files.Definition{
				Path: fmt.Sprintf("internal/pkg/file_%02d.go", i),
				Line: i * 10,
				Text: fmt.Sprintf("func Handler%02d(ctx context.Context) error {", i),
			})
		}
		a.defPick = defPick{open: true, ws: a.workspaces[0].ID, word: "Handler", defs: defs}
		tt := newTester(func() { a.defDialog() }, 900, 680)
		tt.SetDark(true)
		tt.SetLocale("zh-Hans")
		tt.SetPreferences(ui.Preferences{AlwaysShowScrollbars: true})
		tt.Frame()
		tt.Frame()

		if a.defPick.scroll == nil || a.defPick.scroll.MaxY() <= 0 {
			t.Fatalf("expected defDialog to overflow, scroll=%v", a.defPick.scroll)
		}
		row1, ok := tt.Find("internal/pkg/file_01.go:10")
		if !ok {
			t.Fatal("missing first def row")
		}
		if os.Getenv("POSSE_PREVIEW_DIR") != "" {
			savePNG(t, tt, "def-dialog-scrollbar-dark.png")
		}
		barX := row1.X + row1.W + dialogPad - 5
		barY := row1.Y + 10
		tt.Press(ui.Point{X: barX, Y: barY}, 0)
		tt.MoveTo(ui.Point{X: barX, Y: barY + 160})
		tt.Release(ui.Point{X: barX, Y: barY + 160})
		tt.Frame()
		if got := a.defPick.scroll.Y(); got <= 10 {
			t.Fatalf("dragging defDialog edge scrollbar at x=%g failed: Y=%g maxY=%g", barX, got, a.defPick.scroll.MaxY())
		}
	})
}
