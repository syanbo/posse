package daemon

import (
	"context"
	"encoding/json"
	"errors"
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
	raw, _ := json.Marshal(botSaveParams{
		Name:       "UI Reviewer",
		Agent:      "claude",
		Permission: store.BotPermReadOnly,
		Color:      3,
		Memory:     &initMem,
	})
	res, err := d.botSave(ctx, raw)
	if err != nil {
		t.Fatalf("botSave with memory: %v", err)
	}
	saved := res.(botSaveResult).Bot

	memPath := filepath.Join(d.cfg.Home, "bots", saved.ID, "MEMORY.md")
	if _, err := os.Stat(memPath); err != nil {
		t.Fatalf("memory file missing at %s: %v", memPath, err)
	}

	// 2. role.memory.get 与 botBrief / renderContext 注入
	getRaw, _ := json.Marshal(botMemoryParams{ID: saved.ID})
	gotAny, err := d.botMemoryGet(ctx, getRaw)
	if err != nil {
		t.Fatalf("botMemoryGet: %v", err)
	}
	got := gotAny.(botMemoryResult)
	if !strings.Contains(got.Content, "style.go") || got.Bytes == 0 {
		t.Fatalf("unexpected memory get: %+v", got)
	}

	brief := d.botBrief(saved.ID)
	if !strings.Contains(brief, "Bot Long-Term Memory") || !strings.Contains(brief, "style.go") {
		t.Fatalf("botBrief missing long-term memory: %q", brief)
	}

	discText, _ := renderContext(store.ContextSource{
		Discussion: store.Discussion{Key: "d_mem", Title: "Review"},
		Member:     store.Member{ID: "m_1", Name: saved.Name, Agent: "claude", BotID: saved.ID},
		Exec:       store.Execution{ID: "x_1"},
		Members:    []store.Member{{ID: "m_1", Name: saved.Name, Agent: "claude", BotID: saved.ID}},
		Bots:       []store.Bot{saved},
		BotMemory:  d.botMemorySection(saved.ID),
	})
	if !strings.Contains(discText, "Bot Long-Term Memory") || !strings.Contains(discText, "严禁修改 ~/.posse") {
		t.Fatalf("renderContext missing long-term memory: %q", discText)
	}

	// 3. role.memory.set 更新与清空（清空应删文件）
	setRaw, _ := json.Marshal(botMemoryParams{ID: saved.ID, Content: "- 新规则：检查并发锁序"})
	setAny, err := d.botMemorySet(ctx, setRaw)
	if err != nil {
		t.Fatalf("botMemorySet: %v", err)
	}
	if setAny.(botMemoryResult).Content != "- 新规则：检查并发锁序" {
		t.Fatalf("unexpected updated memory: %+v", setAny)
	}

	clearRaw, _ := json.Marshal(botMemoryParams{ID: saved.ID, Content: "   "})
	if _, err := d.botMemorySet(ctx, clearRaw); err != nil {
		t.Fatalf("botMemorySet clear: %v", err)
	}
	if _, err := os.Stat(memPath); !os.IsNotExist(err) {
		t.Fatalf("clearing memory should remove file, stat err=%v", err)
	}

	// 4. 删除角色时同步清理记忆文件；超长记忆被拒绝
	_, _, err = d.writeBotMemory(saved.ID, "- to be deleted")
	if err != nil {
		t.Fatalf("writeBotMemory: %v", err)
	}
	tooLongRaw, _ := json.Marshal(botMemoryParams{ID: saved.ID, Content: strings.Repeat("a", maxBotMemoryBytes+10)})
	if _, err := d.botMemorySet(ctx, tooLongRaw); err == nil || !strings.Contains(err.Error(), "bot memory is too long") {
		t.Fatalf("expected too long error, got %v", err)
	}
	delRaw, _ := json.Marshal(map[string]string{"id": saved.ID})
	if _, err := d.botDelete(ctx, delRaw); err != nil {
		t.Fatalf("botDelete: %v", err)
	}
	if _, err := os.Stat(memPath); !os.IsNotExist(err) {
		t.Fatalf("deleting role should remove memory file, stat err=%v", err)
	}
}

func TestAppendRoleMemoryRefusesOverwriteOnUnreadableOrOversizedFile(t *testing.T) {
	d, _ := newTestDaemon(t)

	// 1. 文件超过 16 KiB 上限时，append 必须报错且逐字节保留原文件不覆盖
	oversizedID := "bot_oversized"
	oversizedPath, ok := d.botMemoryPath(oversizedID)
	if !ok {
		t.Fatal("invalid oversized role id")
	}
	if err := os.MkdirAll(filepath.Dir(oversizedPath), 0o700); err != nil {
		t.Fatal(err)
	}
	origOversized := strings.Repeat("- 保留历史记忆条目\n", 1000) // > 16 KiB
	if len(origOversized) <= maxBotMemoryBytes {
		t.Fatalf("test fixture must exceed %d bytes, got %d", maxBotMemoryBytes, len(origOversized))
	}
	if err := os.WriteFile(oversizedPath, []byte(origOversized), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.appendBotMemory(oversizedID, "新增条目"); err == nil {
		t.Fatal("expected appendBotMemory to fail on oversized MEMORY.md")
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
		unreadablePath, ok := d.botMemoryPath(unreadableID)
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

		if _, _, err := d.appendBotMemory(unreadableID, "新增条目"); err == nil {
			t.Fatal("expected appendBotMemory to fail on unreadable MEMORY.md")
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
	got, _, err := d.appendBotMemory(freshID, "首条记忆")
	if err != nil {
		t.Fatalf("appendBotMemory(fresh): %v", err)
	}
	if got != "- 首条记忆" {
		t.Fatalf("fresh append got %q, want %q", got, "- 首条记忆")
	}
	got2, _, err := d.appendBotMemory(freshID, "首条记忆")
	if err != nil {
		t.Fatalf("appendBotMemory(dedup): %v", err)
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

	// 1. 新路径 MEMORY.md / SOUL.md 超 16KiB：botMemoryGet / botSoulGet / botDetail 必须报错；
	//    同时提示词注入 botMemorySection / botSoulText 保持安全降级不崩溃。
	oversized := saveBot("OversizedBot")
	memPath, _ := d.botMemoryPath(oversized.ID)
	soulPath, _ := d.botSoulPath(oversized.ID)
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

	memReq, _ := json.Marshal(botMemoryParams{ID: oversized.ID})
	if res, err := d.botMemoryGet(ctx, memReq); err == nil {
		t.Fatalf("botMemoryGet should fail on oversized file, got %+v", res)
	}
	if res, err := d.botSoulGet(ctx, memReq); err == nil {
		t.Fatalf("botSoulGet should fail on oversized file, got %+v", res)
	}
	detReq, _ := json.Marshal(map[string]string{"id": oversized.ID})
	if res, err := d.botDetail(ctx, detReq); err == nil {
		t.Fatalf("botDetail should fail on oversized role files, got %+v", res)
	}
	// 提示词注入保持降级安全，不 panic
	_ = d.botMemorySection(oversized.ID)
	_ = d.botSoulText(oversized.ID)

	// 2. 路径为符号链接：严防通过 symlink 读取外部文件。
	symlinked := saveBot("SymlinkBot")
	targetFile := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(targetFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	symMemPath, _ := d.botMemoryPath(symlinked.ID)
	symSoulPath, _ := d.botSoulPath(symlinked.ID)
	if err := os.MkdirAll(filepath.Dir(symMemPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetFile, symMemPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetFile, symSoulPath); err != nil {
		t.Fatal(err)
	}
	symReq, _ := json.Marshal(botMemoryParams{ID: symlinked.ID})
	if res, err := d.botMemoryGet(ctx, symReq); err == nil {
		t.Fatalf("botMemoryGet should fail on symlink, got %+v", res)
	}
	if res, err := d.botSoulGet(ctx, symReq); err == nil {
		t.Fatalf("botSoulGet should fail on symlink, got %+v", res)
	}
	symDetReq, _ := json.Marshal(map[string]string{"id": symlinked.ID})
	if res, err := d.botDetail(ctx, symDetReq); err == nil {
		t.Fatalf("botDetail should fail on symlink, got %+v", res)
	}

	// 3. 路径不可读（chmod 0000）：必须明确报错且不静默返回空串。
	if os.Geteuid() != 0 {
		unreadable := saveBot("UnreadableBot")
		unMemPath, _ := d.botMemoryPath(unreadable.ID)
		unSoulPath, _ := d.botSoulPath(unreadable.ID)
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

		unReq, _ := json.Marshal(botMemoryParams{ID: unreadable.ID})
		if res, err := d.botMemoryGet(ctx, unReq); err == nil {
			t.Fatalf("botMemoryGet should fail on unreadable file, got %+v", res)
		}
		if res, err := d.botSoulGet(ctx, unReq); err == nil {
			t.Fatalf("botSoulGet should fail on unreadable file, got %+v", res)
		}
		unDetReq, _ := json.Marshal(map[string]string{"id": unreadable.ID})
		if res, err := d.botDetail(ctx, unDetReq); err == nil {
			t.Fatalf("botDetail should fail on unreadable file, got %+v", res)
		}
	}
}

func TestAppendRoleMemoryMultilineNormalizeAndDedup(t *testing.T) {
	d, _ := newTestDaemon(t)
	roleID := "bot_multiline_dedup"

	got1, _, err := d.appendBotMemory(roleID, "规则一\n\n- 规则二\n* 规则三\n## 分组\n规则一")
	if err != nil {
		t.Fatalf("first multiline append: %v", err)
	}
	want1 := "- 规则一\n- 规则二\n* 规则三\n## 分组"
	if got1 != want1 {
		t.Fatalf("first append =\n%q\nwant:\n%q", got1, want1)
	}

	// 再次追加相同的多行文本，必须完全幂等去重
	got2, _, err := d.appendBotMemory(roleID, "规则一\n规则二\n* 规则三\n## 分组")
	if err != nil {
		t.Fatalf("second duplicate multiline append: %v", err)
	}
	if got2 != want1 {
		t.Fatalf("duplicate multiline append was not deduped:\n%q\nwant:\n%q", got2, want1)
	}

	// 混合已存在行与新行，仅追加未出现的新行
	got3, _, err := d.appendBotMemory(roleID, "规则二\n规则四\n- 规则四")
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

	resAny, err := d.botSave(ctx, roleStage1JSON(t, botSaveParams{
		Name:       "AnchorGuard",
		Agent:      "claude",
		Permission: store.BotPermAsk,
	}))
	if err != nil {
		t.Fatal(err)
	}
	bot := resAny.(botSaveResult).Bot

	// 1. 验证正常长度记忆返回注入上限与未截断标记，以及超长单行尾部裁剪不退化为空串
	sample := "- [2026-12-26] gofmt must use GOROOT binary"
	setRaw, _ := json.Marshal(botMemoryParams{ID: bot.ID, Mode: "set", Content: sample})
	setResAny, err := d.botMemorySet(ctx, setRaw)
	if err != nil {
		t.Fatalf("botMemorySet: %v", err)
	}
	mr := setResAny.(botMemoryResult)
	if mr.InjectLimitBytes != maxBotMemoryInjectBytes || mr.InjectTruncated {
		t.Fatalf("unexpected memory metrics: %+v", mr)
	}
	// 直接传入带尾换行的超长单行，trimBotMemoryTailForInject 也不得退化为空串
	if tail := trimBotMemoryTailForInject(strings.Repeat("汉", 2000)+"\n", maxBotMemoryInjectBytes); tail == "" || len(tail) > maxBotMemoryInjectBytes {
		t.Fatalf("unexpected single-line tail trim len=%d", len(tail))
	}

	// 2. 验证超过 4000B 注入上限时，botMemorySection 采用尾部优先保留最新追加的条目（5/5 存活，对比旧头部截断 0/5）
	var lines []string
	for i := 0; i < 45; i++ {
		lines = append(lines, fmt.Sprintf("- [2026-11-01] historical rule #%02d %s (ref: old.go)", i, strings.Repeat("x", 60)))
	}
	if _, _, err := d.writeBotMemory(bot.ID, strings.Join(lines, "\n")); err != nil {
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
		if _, _, err := d.appendBotMemory(bot.ID, n); err != nil {
			t.Fatal(err)
		}
	}
	getRaw, _ := json.Marshal(botMemoryParams{ID: bot.ID})
	getRes := mustRoleMemoryResult(t, d, ctx, getRaw)
	if !getRes.InjectTruncated || getRes.Bytes <= maxBotMemoryInjectBytes {
		t.Fatalf("expected oversized memory > %d bytes, got %+v", maxBotMemoryInjectBytes, getRes)
	}
	section := d.botMemorySection(bot.ID)
	for _, n := range newNotes {
		if !strings.Contains(section, n) {
			t.Fatalf("newly appended note %q lost from botMemorySection", n)
		}
	}
	if strings.Contains(section, lines[0]) {
		t.Fatal("oldest overflowing entry should be trimmed before newest entries")
	}
}

func TestBotMemoryAndSoulExactMaxBytesRoundTrip(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()
	bot, err := d.store.SaveBot(store.Bot{
		Name:       "exact-max-bot",
		Agent:      "claude",
		Permission: store.BotPermReadOnly,
	})
	if err != nil {
		t.Fatal(err)
	}

	exactMem := strings.Repeat("m", maxBotMemoryBytes)
	if _, _, err := d.writeBotMemory(bot.ID, exactMem); err != nil {
		t.Fatalf("writeBotMemory(exact): %v", err)
	}
	gotMemStrict, _, err := d.readBotMemoryStrict(bot.ID)
	if err != nil {
		t.Fatalf("readBotMemoryStrict(exact): %v", err)
	}
	if gotMemStrict != exactMem {
		t.Fatalf("readBotMemoryStrict len = %d, want %d", len(gotMemStrict), len(exactMem))
	}
	gotMemLoose, _, err := d.readBotMemory(bot.ID)
	if err != nil {
		t.Fatalf("readBotMemory(exact): %v", err)
	}
	if gotMemLoose != exactMem {
		t.Fatalf("readBotMemory len = %d, want %d", len(gotMemLoose), len(exactMem))
	}

	exactSoul := strings.Repeat("s", maxBotSoulBytes)
	if _, _, err := d.writeBotSoul(bot.ID, exactSoul); err != nil {
		t.Fatalf("writeBotSoul(exact): %v", err)
	}
	gotSoulStrict, _, err := d.readBotSoulStrict(bot.ID)
	if err != nil {
		t.Fatalf("readBotSoulStrict(exact): %v", err)
	}
	if gotSoulStrict != exactSoul {
		t.Fatalf("readBotSoulStrict len = %d, want %d", len(gotSoulStrict), len(exactSoul))
	}
	gotSoulLoose, _, err := d.readBotSoul(bot.ID)
	if err != nil {
		t.Fatalf("readBotSoul(exact): %v", err)
	}
	if gotSoulLoose != exactSoul {
		t.Fatalf("readBotSoul len = %d, want %d", len(gotSoulLoose), len(exactSoul))
	}

	getRaw, _ := json.Marshal(botMemoryParams{ID: bot.ID})
	if res := mustRoleMemoryResult(t, d, ctx, getRaw); res.Bytes != maxBotMemoryBytes {
		t.Fatalf("botMemoryGet bytes = %d, want %d", res.Bytes, maxBotMemoryBytes)
	}

	// 外部编辑器保存带 CRLF 结尾的 16 KiB 文件也应可正常读取。
	memPath, _ := d.botMemoryPath(bot.ID)
	if err := os.WriteFile(memPath, []byte(exactMem+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _, err := d.readBotMemoryStrict(bot.ID); err != nil || got != exactMem {
		t.Fatalf("readBotMemoryStrict(exact+CRLF) = (len %d, %v), want %d", len(got), err, len(exactMem))
	}

	// 磁盘上写入 max+1 个非空白字节（无结尾换行）仍必须被严格与宽松读双双拒绝。
	if err := os.WriteFile(memPath, []byte(strings.Repeat("x", maxBotMemoryBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.readBotMemoryStrict(bot.ID); !errors.Is(err, errBotFileTooLarge) {
		t.Fatalf("readBotMemoryStrict(max+1 non-ws) err = %v, want errBotFileTooLarge", err)
	}
	if loose, _, err := d.readBotMemory(bot.ID); err != nil || loose != "" {
		t.Fatalf("readBotMemory(max+1 non-ws) = (%q, %v), want empty", loose, err)
	}
}

func mustRoleMemoryResult(t *testing.T, d *Daemon, ctx context.Context, raw json.RawMessage) botMemoryResult {
	t.Helper()
	anyRes, err := d.botMemoryGet(ctx, raw)
	if err != nil {
		t.Fatalf("botMemoryGet: %v", err)
	}
	return anyRes.(botMemoryResult)
}
