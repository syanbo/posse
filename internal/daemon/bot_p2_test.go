package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"posse/internal/store"
)

func TestRoleLongTermMemoryAndPromptInjection(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	// 1. 新建角色时可直接附带长期记忆，并落盘到 $POSSE_HOME/role-memory/<id>.md
	initMem := "- 优先使用 style.go 里的间距常量\n- 严禁修改 ~/.posse"
	raw, _ := json.Marshal(roleSaveParams{
		Name:       "UI Reviewer",
		Agent:      "claude",
		Permission: store.BotPermReadOnly,
		Color:      3,
		Memory:     &initMem,
	})
	res, err := d.roleSave(ctx, raw)
	if err != nil {
		t.Fatalf("roleSave with memory: %v", err)
	}
	saved := res.(roleSaveResult).Bot

	memPath := filepath.Join(d.cfg.Home, "bots", saved.ID, "MEMORY.md")
	if _, err := os.Stat(memPath); err != nil {
		t.Fatalf("memory file missing at %s: %v", memPath, err)
	}

	// 2. role.memory.get 与 roleBrief / renderContext 注入
	getRaw, _ := json.Marshal(roleMemoryParams{ID: saved.ID})
	gotAny, err := d.roleMemoryGet(ctx, getRaw)
	if err != nil {
		t.Fatalf("roleMemoryGet: %v", err)
	}
	got := gotAny.(roleMemoryResult)
	if !strings.Contains(got.Content, "style.go") || got.Bytes == 0 {
		t.Fatalf("unexpected memory get: %+v", got)
	}

	brief := d.roleBrief(saved.ID)
	if !strings.Contains(brief, "Role Long-Term Memory") || !strings.Contains(brief, "style.go") {
		t.Fatalf("roleBrief missing long-term memory: %q", brief)
	}

	discText, _ := renderContext(store.ContextSource{
		Discussion: store.Discussion{Key: "d_mem", Title: "Review"},
		Member:     store.Member{ID: "m_1", Name: saved.Name, Agent: "claude", Role: "Review", BotID: saved.ID},
		Exec:       store.Execution{ID: "x_1"},
		Members:    []store.Member{{ID: "m_1", Name: saved.Name, Agent: "claude", Role: "Review", BotID: saved.ID}},
		Bots:       []store.Bot{saved},
		BotMemory:  d.roleMemorySection(saved.ID),
	})
	if !strings.Contains(discText, "Role Long-Term Memory") || !strings.Contains(discText, "严禁修改 ~/.posse") {
		t.Fatalf("renderContext missing long-term memory: %q", discText)
	}

	// 3. role.memory.set 更新与清空（清空应删文件）
	setRaw, _ := json.Marshal(roleMemoryParams{ID: saved.ID, Content: "- 新规则：检查并发锁序"})
	setAny, err := d.roleMemorySet(ctx, setRaw)
	if err != nil {
		t.Fatalf("roleMemorySet: %v", err)
	}
	if setAny.(roleMemoryResult).Content != "- 新规则：检查并发锁序" {
		t.Fatalf("unexpected updated memory: %+v", setAny)
	}

	clearRaw, _ := json.Marshal(roleMemoryParams{ID: saved.ID, Content: "   "})
	if _, err := d.roleMemorySet(ctx, clearRaw); err != nil {
		t.Fatalf("roleMemorySet clear: %v", err)
	}
	if _, err := os.Stat(memPath); !os.IsNotExist(err) {
		t.Fatalf("clearing memory should remove file, stat err=%v", err)
	}

	// 4. 删除角色时同步清理记忆文件；超长记忆被拒绝
	_, _, err = d.writeRoleMemory(saved.ID, "- to be deleted")
	if err != nil {
		t.Fatalf("writeBotMemory: %v", err)
	}
	tooLongRaw, _ := json.Marshal(roleMemoryParams{ID: saved.ID, Content: strings.Repeat("a", maxRoleMemoryBytes+10)})
	if _, err := d.roleMemorySet(ctx, tooLongRaw); err == nil || !strings.Contains(err.Error(), "role memory is too long") {
		t.Fatalf("expected too long error, got %v", err)
	}
	delRaw, _ := json.Marshal(map[string]string{"id": saved.ID})
	if _, err := d.roleDelete(ctx, delRaw); err != nil {
		t.Fatalf("roleDelete: %v", err)
	}
	if _, err := os.Stat(memPath); !os.IsNotExist(err) {
		t.Fatalf("deleting role should remove memory file, stat err=%v", err)
	}
}

func TestAppendRoleMemoryRefusesOverwriteOnUnreadableOrOversizedFile(t *testing.T) {
	d, _ := newTestDaemon(t)

	// 1. 文件超过 16 KiB 上限时，append 必须报错且逐字节保留原文件不覆盖
	oversizedID := "bot_oversized"
	oversizedPath, ok := d.roleMemoryPath(oversizedID)
	if !ok {
		t.Fatal("invalid oversized role id")
	}
	if err := os.MkdirAll(filepath.Dir(oversizedPath), 0o700); err != nil {
		t.Fatal(err)
	}
	origOversized := strings.Repeat("- 保留历史记忆条目\n", 1000) // > 16 KiB
	if len(origOversized) <= maxRoleMemoryBytes {
		t.Fatalf("test fixture must exceed %d bytes, got %d", maxRoleMemoryBytes, len(origOversized))
	}
	if err := os.WriteFile(oversizedPath, []byte(origOversized), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.appendRoleMemory(oversizedID, "新增条目"); err == nil {
		t.Fatal("expected appendRoleMemory to fail on oversized MEMORY.md")
	}
	gotOversized, err := os.ReadFile(oversizedPath)
	if err != nil {
		t.Fatalf("read oversized MEMORY.md after failed append: %v", err)
	}
	if string(gotOversized) != origOversized {
		t.Fatalf("oversized MEMORY.md was modified/overwritten (len %d vs %d)", len(gotOversized), len(origOversized))
	}

	// 2. 文件存在但不可读（chmod 0000）时，append 必须报错且不覆盖原文件
	if os.Geteuid() != 0 {
		unreadableID := "bot_unreadable"
		unreadablePath, ok := d.roleMemoryPath(unreadableID)
		if !ok {
			t.Fatal("invalid unreadable role id")
		}
		if err := os.MkdirAll(filepath.Dir(unreadablePath), 0o700); err != nil {
			t.Fatal(err)
		}
		origUnreadable := "- 不可读但必须保留的原记忆\n"
		if err := os.WriteFile(unreadablePath, []byte(origUnreadable), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(unreadablePath, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(unreadablePath, 0o600) })

		if _, _, err := d.appendRoleMemory(unreadableID, "新增条目"); err == nil {
			t.Fatal("expected appendRoleMemory to fail on unreadable MEMORY.md")
		}
		if err := os.Chmod(unreadablePath, 0o600); err != nil {
			t.Fatal(err)
		}
		gotUnreadable, err := os.ReadFile(unreadablePath)
		if err != nil {
			t.Fatalf("read unreadable MEMORY.md after failed append: %v", err)
		}
		if string(gotUnreadable) != origUnreadable {
			t.Fatalf("unreadable MEMORY.md was overwritten: got %q, want %q", string(gotUnreadable), origUnreadable)
		}
	}

	// 3. 文件不存在时正常新建，后续重复追加保持幂等去重
	freshID := "bot_fresh"
	got, _, err := d.appendRoleMemory(freshID, "首条记忆")
	if err != nil {
		t.Fatalf("appendRoleMemory(fresh): %v", err)
	}
	if got != "- 首条记忆" {
		t.Fatalf("fresh append got %q, want %q", got, "- 首条记忆")
	}
	got2, _, err := d.appendRoleMemory(freshID, "首条记忆")
	if err != nil {
		t.Fatalf("appendRoleMemory(dedup): %v", err)
	}
	if got2 != "- 首条记忆" {
		t.Fatalf("dedup append got %q, want %q", got2, "- 首条记忆")
	}
}

func TestRoleDocGetAndDetailStrictRejectsInvalidFilesWithoutLegacyFallback(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	saveBot := func(name string) store.Bot {
		t.Helper()
		b, err := d.store.SaveBot(store.Bot{
			Name:       name,
			Agent:      "claude",
			Permission: store.BotPermReadOnly,
		})
		if err != nil {
			t.Fatalf("SaveBot(%s): %v", name, err)
		}
		return b
	}

	writeLegacy := func(botID, soul, mem string) {
		t.Helper()
		legacyDir, ok := d.legacyRoleDirPath(botID)
		if !ok {
			t.Fatal("invalid legacy role dir")
		}
		if err := os.MkdirAll(legacyDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if soul != "" {
			if err := os.WriteFile(filepath.Join(legacyDir, "SOUL.md"), []byte(soul), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if mem != "" {
			if err := os.WriteFile(filepath.Join(legacyDir, "MEMORY.md"), []byte(mem), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	// 1. 新路径 MEMORY.md / SOUL.md 超 16KiB：roleMemoryGet / roleSoulGet / roleDetail 必须报错且不回退旧目录；
	//    同时提示词注入 roleMemorySection / roleSoulText 保持安全降级不崩溃。
	oversized := saveBot("OversizedRole")
	writeLegacy(oversized.ID, "legacy soul fallback", "- legacy mem fallback")
	memPath, _ := d.roleMemoryPath(oversized.ID)
	soulPath, _ := d.roleSoulPath(oversized.ID)
	if err := os.MkdirAll(filepath.Dir(memPath), 0o700); err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("- 超限记忆条目\n", 1500)
	if err := os.WriteFile(memPath, []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(soulPath, []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}

	memReq, _ := json.Marshal(roleMemoryParams{ID: oversized.ID})
	if res, err := d.roleMemoryGet(ctx, memReq); err == nil {
		t.Fatalf("roleMemoryGet should fail on oversized file, got %+v", res)
	}
	if res, err := d.roleSoulGet(ctx, memReq); err == nil {
		t.Fatalf("roleSoulGet should fail on oversized file, got %+v", res)
	}
	detReq, _ := json.Marshal(map[string]string{"id": oversized.ID})
	if res, err := d.roleDetail(ctx, detReq); err == nil {
		t.Fatalf("roleDetail should fail on oversized role files, got %+v", res)
	}
	// 提示词注入保持降级安全，不 panic
	_ = d.roleMemorySection(oversized.ID)
	_ = d.roleSoulText(oversized.ID)

	// 2. 新路径为符号链接：严防通过 symlink 读取外部文件或穿透到旧目录。
	symlinked := saveBot("SymlinkRole")
	writeLegacy(symlinked.ID, "legacy soul should not leak", "- legacy mem should not leak")
	targetFile := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(targetFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	symMemPath, _ := d.roleMemoryPath(symlinked.ID)
	symSoulPath, _ := d.roleSoulPath(symlinked.ID)
	if err := os.MkdirAll(filepath.Dir(symMemPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetFile, symMemPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetFile, symSoulPath); err != nil {
		t.Fatal(err)
	}
	symReq, _ := json.Marshal(roleMemoryParams{ID: symlinked.ID})
	if res, err := d.roleMemoryGet(ctx, symReq); err == nil {
		t.Fatalf("roleMemoryGet should fail on symlink, got %+v", res)
	}
	if res, err := d.roleSoulGet(ctx, symReq); err == nil {
		t.Fatalf("roleSoulGet should fail on symlink, got %+v", res)
	}
	symDetReq, _ := json.Marshal(map[string]string{"id": symlinked.ID})
	if res, err := d.roleDetail(ctx, symDetReq); err == nil {
		t.Fatalf("roleDetail should fail on symlink, got %+v", res)
	}

	// 3. 新路径不可读（chmod 0000）：必须明确报错且不静默返回空串或穿透旧目录。
	if os.Geteuid() != 0 {
		unreadable := saveBot("UnreadableRole")
		writeLegacy(unreadable.ID, "legacy soul", "- legacy mem")
		unMemPath, _ := d.roleMemoryPath(unreadable.ID)
		unSoulPath, _ := d.roleSoulPath(unreadable.ID)
		if err := os.MkdirAll(filepath.Dir(unMemPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(unMemPath, []byte("- private memory\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(unSoulPath, []byte("private soul\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(unMemPath, 0o000); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(unSoulPath, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = os.Chmod(unMemPath, 0o600)
			_ = os.Chmod(unSoulPath, 0o600)
		})

		unReq, _ := json.Marshal(roleMemoryParams{ID: unreadable.ID})
		if res, err := d.roleMemoryGet(ctx, unReq); err == nil {
			t.Fatalf("roleMemoryGet should fail on unreadable file, got %+v", res)
		}
		if res, err := d.roleSoulGet(ctx, unReq); err == nil {
			t.Fatalf("roleSoulGet should fail on unreadable file, got %+v", res)
		}
		unDetReq, _ := json.Marshal(map[string]string{"id": unreadable.ID})
		if res, err := d.roleDetail(ctx, unDetReq); err == nil {
			t.Fatalf("roleDetail should fail on unreadable file, got %+v", res)
		}
	}
}

func TestAppendRoleMemoryMultilineNormalizeAndDedup(t *testing.T) {
	d, _ := newTestDaemon(t)
	roleID := "bot_multiline_dedup"

	got1, _, err := d.appendRoleMemory(roleID, "规则一\n\n- 规则二\n* 规则三\n## 分组\n规则一")
	if err != nil {
		t.Fatalf("first multiline append: %v", err)
	}
	want1 := "- 规则一\n- 规则二\n* 规则三\n## 分组"
	if got1 != want1 {
		t.Fatalf("first append =\n%q\nwant:\n%q", got1, want1)
	}

	// 再次追加相同的多行文本，必须完全幂等去重
	got2, _, err := d.appendRoleMemory(roleID, "规则一\n规则二\n* 规则三\n## 分组")
	if err != nil {
		t.Fatalf("second duplicate multiline append: %v", err)
	}
	if got2 != want1 {
		t.Fatalf("duplicate multiline append was not deduped:\n%q\nwant:\n%q", got2, want1)
	}

	// 混合已存在行与新行，仅追加未出现的新行
	got3, _, err := d.appendRoleMemory(roleID, "规则二\n规则四\n- 规则四")
	if err != nil {
		t.Fatalf("mixed multiline append: %v", err)
	}
	want3 := want1 + "\n- 规则四"
	if got3 != want3 {
		t.Fatalf("mixed multiline append =\n%q\nwant:\n%q", got3, want3)
	}
}

func TestRoleMemoryProvenanceMetricsAndTailInjection(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	resAny, err := d.roleSave(ctx, roleStage1JSON(t, roleSaveParams{
		Name:       "AnchorGuard",
		Agent:      "claude",
		Permission: store.BotPermAsk,
	}))
	if err != nil {
		t.Fatal(err)
	}
	bot := resAny.(roleSaveResult).Bot

	// 1. 验证各类 L2 溯源锚点识别（文件、同时含数字与 a-f 的 commit SHA、单测名、会话/任务/复盘编号），
	//    且纯 a-f 英文词、纯数字常量（20261226 / 129600000）以及 "session history" / "task worker" 等普通英文词组不误判为锚点
	sample := strings.Join([]string{
		"# Memory",
		"- [2026-12-26] gofmt must use GOROOT binary (ref: AGENTS.md)",
		"- [2026-12-26] propagate PeerPID into desktop.call opCtx (5a41bbb2)",
		"- [2026-12-26] check orphan subshell SID (TestHistorySecurityGatesDesktopCallAndOrphanSubshell)",
		"- [2026-12-26] reconnect root cause (session 11111111-1111-4111-8111-111111111111#14)",
		"- [2026-12-26] effaced facade acceded beaded without real reference",
		"- [2026-12-26] session history and task worker timeout 129600000 on 20261226 without real anchor",
		"- vague unanchored rule that can go stale silently",
	}, "\n")
	setRaw, _ := json.Marshal(roleMemoryParams{ID: bot.ID, Mode: "set", Content: sample})
	setResAny, err := d.roleMemorySet(ctx, setRaw)
	if err != nil {
		t.Fatalf("roleMemorySet: %v", err)
	}
	mr := setResAny.(roleMemoryResult)
	if mr.Entries != 7 || mr.AnchoredEntries != 4 || mr.UnanchoredEntries != 3 || mr.InjectLimitBytes != maxRoleMemoryInjectBytes || mr.InjectTruncated {
		t.Fatalf("unexpected provenance metrics: %+v", mr)
	}
	// 直接传入带尾换行的超长单行，trimRoleMemoryTailForInject 也不得退化为空串
	if tail := trimRoleMemoryTailForInject(strings.Repeat("汉", 2000)+"\n", maxRoleMemoryInjectBytes); tail == "" || len(tail) > maxRoleMemoryInjectBytes {
		t.Fatalf("unexpected single-line tail trim len=%d", len(tail))
	}

	// 2. 验证超过 4000B 注入上限时，roleMemorySection 采用尾部优先保留最新追加的条目（5/5 存活，对比旧头部截断 0/5）
	var lines []string
	for i := 0; i < 45; i++ {
		lines = append(lines, fmt.Sprintf("- [2026-11-01] historical rule #%02d %s (ref: old.go)", i, strings.Repeat("x", 60)))
	}
	if _, _, err := d.writeRoleMemory(bot.ID, strings.Join(lines, "\n")); err != nil {
		t.Fatal(err)
	}
	newNotes := []string{
		"[2026-12-26] fresh lesson alpha (ref: internal/history/history.go:830)",
		"[2026-12-26] fresh lesson beta (ref: 5a41bbb2)",
		"[2026-12-26] fresh lesson gamma (ref: TestSearchRecencyDecayVsLexicalPrecision)",
		"[2026-12-26] fresh lesson delta (ref: postmortem 016)",
		"[2026-12-26] fresh lesson epsilon (ref: k_8e1eba73)",
	}
	for _, n := range newNotes {
		if _, _, err := d.appendRoleMemory(bot.ID, n); err != nil {
			t.Fatal(err)
		}
	}
	getRaw, _ := json.Marshal(roleMemoryParams{ID: bot.ID})
	getRes := mustRoleMemoryResult(t, d, ctx, getRaw)
	if !getRes.InjectTruncated || getRes.Bytes <= maxRoleMemoryInjectBytes {
		t.Fatalf("expected oversized memory > %d bytes, got %+v", maxRoleMemoryInjectBytes, getRes)
	}
	section := d.roleMemorySection(bot.ID)
	for _, n := range newNotes {
		if !strings.Contains(section, n) {
			t.Fatalf("newly appended note %q lost from roleMemorySection", n)
		}
	}
	if strings.Contains(section, lines[0]) {
		t.Fatal("oldest overflowing entry should be trimmed before newest entries")
	}
}

func mustRoleMemoryResult(t *testing.T, d *Daemon, ctx context.Context, raw json.RawMessage) roleMemoryResult {
	t.Helper()
	anyRes, err := d.roleMemoryGet(ctx, raw)
	if err != nil {
		t.Fatalf("roleMemoryGet: %v", err)
	}
	return anyRes.(roleMemoryResult)
}
