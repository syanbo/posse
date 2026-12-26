package app

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"posse/internal/store"
)

func TestParseBotBundlePreviewJSONAndMarkdown(t *testing.T) {
	// 1. 标准 JSON 分享包 + CLI --json 外层信封 + skip 权限降级预览
	bundle := map[string]any{
		"schema":  botShareSchema,
		"version": botShareVersion,
		"bot": map[string]any{
			"name":              "AuditBot",
			"description":       "Review code in /Users/alice/work/repo",
			"agent":             "claude",
			"permission":        store.BotPermSkip,
			"readOnlyHosts":     []string{"api.github.com"},
			"allowedMcpServers": []string{"github"},
			"soul":              "Check diffs carefully.",
		},
		"memory": "- remember tests",
	}
	cliWrapped, _ := json.Marshal(map[string]any{"ok": true, "result": bundle})
	prev, paths, st := parseBotBundlePreview(string(cliWrapped), "")
	if st != botPreviewOK || prev == nil || prev.Format != "json" {
		t.Fatalf("parse json envelope = (%+v, %v, %v), want OK json", prev, paths, st)
	}
	if len(paths) != 1 || paths[0] != "/Users/alice/work/repo" {
		t.Fatalf("detected paths = %v, want [/Users/alice/work/repo]", paths)
	}
	perm, skipDown, roDown := previewBotEffectivePermission(prev)
	if perm != store.BotPermAsk || !skipDown || roDown {
		t.Fatalf("effective perm = (%q, skip=%v, ro=%v), want (ask, true, false)", perm, skipDown, roDown)
	}

	// 2. Markdown 机器人定义 + grok 不支持硬只读降级预览
	md := "---\nname: GrokReader\nagent: grok\npermission: readonly\nreadOnlyHosts:\n  - \"gitlab.example.com\"\n---\n\n# Soul\nRead only helper.\n"
	prevMD, _, stMD := parseBotBundlePreview(md, "")
	if stMD != botPreviewOK || prevMD == nil || prevMD.Format != "md" || prevMD.Bot.Name != "GrokReader" {
		t.Fatalf("parse md = (%+v, %v), want OK md", prevMD, stMD)
	}
	perm, skipDown, roDown = previewBotEffectivePermission(prevMD)
	if perm != store.BotPermAsk || skipDown || !roDown {
		t.Fatalf("grok readonly perm = (%q, skip=%v, ro=%v), want (ask, false, true)", perm, skipDown, roDown)
	}

	// 3. CLI `--format md --json` 信封兼容
	mdEnv, _ := json.Marshal(map[string]any{
		"ok": true,
		"result": map[string]any{
			"format":   "md",
			"filename": "grok.md",
			"content":  md,
		},
	})
	prevEnv, _, stEnv := parseBotBundlePreview(string(mdEnv), "")
	if stEnv != botPreviewOK || prevEnv == nil || prevEnv.Format != "md" {
		t.Fatalf("parse md cli envelope = (%+v, %v), want OK md", prevEnv, stEnv)
	}

	// 4. 无 frontmatter 的普通文本（非 .md 文件）拒绝
	if _, _, badSt := parseBotBundlePreview("just some random error log", ""); badSt != botPreviewInvalid {
		t.Fatalf("plain text status = %v, want botPreviewInvalid", badSt)
	}
}

func TestPreviewBotRenamedTargetAndFileName(t *testing.T) {
	longName := strings.Repeat("机", botShareMaxNameRune)
	existing := []store.Bot{
		{ID: "bot_1", Name: "Reviewer"},
		{ID: "bot_2", Name: longName},
	}
	target, collided := previewBotRenamedTarget("reviewer", existing)
	if !collided || target != "reviewer (2)" {
		t.Fatalf("previewBotRenamedTarget(reviewer) = (%q, %v), want (reviewer (2), true)", target, collided)
	}
	targetLong, collidedLong := previewBotRenamedTarget(longName, existing)
	if !collidedLong || utf8.RuneCountInString(targetLong) > botShareMaxNameRune || !strings.HasSuffix(targetLong, " (2)") {
		t.Fatalf("previewBotRenamedTarget(long) = (%q, %v, runes=%d)", targetLong, collidedLong, utf8.RuneCountInString(targetLong))
	}
	if fn := botExportFileName("My / Bot", false); fn != "My---Bot.posse-bot.json" {
		t.Fatalf("botExportFileName json = %q", fn)
	}
	if fn := botExportFileName("My / Bot", true); fn != "My---Bot.md" {
		t.Fatalf("botExportFileName md = %q", fn)
	}
}

func TestBotShareDialogResetOnWindowClose(t *testing.T) {
	a := &app{}
	a.rolesWin.share.exporting = true
	a.rolesWin.share.importing = true
	a.rolesWin.share.importRaw = `{"schema":"posse.bot.v1"}`
	a.rolesWin.share.importWarnBotID = "bot_1"
	a.rolesWin.share.importWarnings = []string{"warn"}
	genBeforeExp := a.rolesWin.share.exportGen
	genBeforeImp := a.rolesWin.share.importGen

	a.resetRolesWindowClosedState()

	st := a.rolesWin.share
	if st.exporting || st.importing || st.importRaw != "" || len(st.importWarnings) != 0 {
		t.Fatalf("share state not cleared on window close: %+v", st)
	}
	if st.exportGen <= genBeforeExp || st.importGen <= genBeforeImp {
		t.Fatalf("generations did not increment on close: exp=%d->%d imp=%d->%d", genBeforeExp, st.exportGen, genBeforeImp, st.importGen)
	}
}

func TestBotShareDialogsHeadlessUI(t *testing.T) {
	a := previewApp(t)
	a.selected = "w1"
	a.roles.loaded = true
	a.roles.list = samplePreviewRoles()
	a.openRolesWindow()

	tt := newRolesPreviewTesterSize(a, true, rolesWindowWidth, rolesWindowHeight)
	if !tt.HasText("导入…") || !tt.HasText("分享") {
		t.Fatal("roles window missing Import or Share button")
	}

	// 1. 导出弹窗：展示白名单、技能、脚本、MEMORY.md 勾选框，切 Markdown 显示 Markdown 说明
	st := &a.rolesWin.share
	st.exporting = true
	st.exportLoading = false
	st.exportTarget = a.roles.list[0]
	st.exportPreview = &botExportPreviewResult{
		BotID:             a.roles.list[0].ID,
		BotName:           a.roles.list[0].Name,
		Agent:             a.roles.list[0].Agent,
		Permission:        a.roles.list[0].Permission,
		HasSoul:           true,
		HasMemory:         true,
		MemoryBytes:       128,
		HasCustomAvatar:   true,
		ReadOnlyHosts:     []string{"api.github.com"},
		AllowedMCPServers: []string{"github"},
		Skills: []scheduleAssetCandidate{{
			ID: "code-audit", Kind: "skill", Label: "code-audit", SourcePath: "/tmp/skills/code-audit", FileCount: 2, Bytes: 300, Selected: true,
		}},
		Scripts: []scheduleAssetCandidate{{
			ID: "/tmp/check.sh", Kind: "script", Label: "check.sh", SourcePath: "/tmp/check.sh", FileCount: 1, Bytes: 40, Selected: true,
		}},
	}
	st.exportSkills = map[string]bool{"code-audit": true}
	st.exportScripts = map[string]bool{"/tmp/check.sh": true}
	a.markRolesDirty()
	tt.Frame()

	for _, want := range []string{"分享机器人", "HTTPS: api.github.com", "MCP: github", "code-audit", "check.sh", "包含长期记忆 MEMORY.md", "自定义上传头像不会随包导出"} {
		if !tt.HasText(want) {
			t.Fatalf("export dialog (JSON) missing expected text %q", want)
		}
	}

	// 切换到 Markdown 格式
	st.exportFormat = 1
	a.markRolesDirty()
	tt.Frame()
	if !tt.HasText("Markdown 格式仅导出基础配置与 SOUL.md") {
		t.Fatal("export dialog (MD) missing markdown format note")
	}
	a.closeBotExportDialog()
	tt.Frame()

	// 2. 导入弹窗：粘贴带 skip、白名单、同名冲突、技能与脚本的 JSON 分享包，展开源码审查
	rawBundle, _ := json.Marshal(map[string]any{
		"schema":  botShareSchema,
		"version": botShareVersion,
		"bot": map[string]any{
			"name":              a.roles.list[0].Name,
			"description":       "导入测试机器人",
			"agent":             "claude",
			"permission":        store.BotPermSkip,
			"readOnlyHosts":     []string{"api.github.com"},
			"allowedMcpServers": []string{"github"},
			"soul":              "# Soul\nVerify everything.",
		},
		"memory": "- keep notes",
		"skills": []map[string]any{{
			"name": "code-audit",
			"files": []map[string]any{{
				"path":    "SKILL.md",
				"content": "# Audit Skill\necho verify_skill_source",
			}},
		}},
		"scripts": []map[string]any{{
			"path":       "check.sh",
			"content":    "#!/bin/sh\necho verify_script_source",
			"executable": true,
		}},
		"hints": map[string]any{
			"hadTrustedScripts": true,
			"hadCustomAvatar":   true,
		},
	})
	st.importing = true
	st.importRaw = string(rawBundle)
	st.importScripts = true
	st.importMemory = true
	st.importAllowlists = true
	a.markRolesDirty()
	tt.Frame()

	for _, want := range []string{
		"导入机器人",
		"JSON 分享包",
		"导入域名与 MCP 白名单",
		"HTTPS: api.github.com",
		"MCP: github",
		"code-audit/SKILL.md",
		"check.sh",
		"降级为「需审批」",
		"将自动新建为「" + a.roles.list[0].Name + " (2)」",
	} {
		if !tt.HasText(want) {
			t.Fatalf("import dialog missing expected preview text %q", want)
		}
	}

	// 展开脚本源码审查面板
	st.importInspectKey = "script:check.sh"
	a.markRolesDirty()
	tt.Frame()
	if !tt.HasText("verify_script_source") {
		t.Fatal("import dialog code inspection panel did not render script source")
	}

	a.closeBotImportDialog()

	// 3. 验证导入后详情顶部的多行告警条渲染与关闭
	st.importWarnBotID = a.roles.list[0].ID
	st.importWarnings = []string{"imported bot had skip permission; downgraded to ask", "trusted script allowlist was not imported"}
	a.markRolesDirty()
	tt.Frame()
	if !tt.HasText("导入提示") || !tt.HasText("downgraded to ask") {
		t.Fatal("import warnings banner not rendered on bot detail pane")
	}
}
