package app

import (
	"testing"

	"posse/internal/agent"
	"posse/locales"
)

func TestSettingsHistoryRecallDefaultOffAndToggle(t *testing.T) {
	a := previewApp(t)
	a.home = t.TempDir()
	a.historyRecall = agent.HistoryRecall(a.home)
	if a.historyRecall {
		t.Fatal("expected HistoryRecall to default to false")
	}

	a.openSettingsRoute(settingsRouteAgent)
	m := locales.In("zh-Hans")
	tt := newTester(a.settingsWindowView, settingsWindowWidth, 760)
	settle(tt)

	for _, want := range []string{
		m.SettingsHistoryRecallTitle(),
		m.SettingsHistoryRecallEnable(),
		m.SettingsHistoryRecallNote(),
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q on Agent settings page, got %v", want, tt.Texts())
		}
	}

	// 设置搜索输入 "历史回溯" 应能命中该卡片
	a.settings.search = "历史回溯"
	a.markSettingsDirty()
	settle(tt)
	if !tt.HasText(m.SettingsHistoryRecallTitle()) {
		t.Fatalf("settings search missed history recall entry: %v", tt.Texts())
	}
	a.settings.search = ""

	// 切换开启并写回 agents.json，关闭后同样实时落盘
	a.setHistoryRecall(true)
	if !a.historyRecall || !agent.HistoryRecall(a.home) {
		t.Fatal("expected HistoryRecall=true in memory and agents.json")
	}
	a.setHistoryRecall(false)
	if a.historyRecall || agent.HistoryRecall(a.home) {
		t.Fatal("expected HistoryRecall=false after turning off")
	}
}
