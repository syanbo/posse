package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/botavatar"
	"posse/internal/errtext"
	"posse/internal/store"
)

func TestRoleRPCs(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	// 初始为空
	rawList, err := d.botList(ctx, nil)
	if err != nil {
		t.Fatalf("botList: %v", err)
	}
	listMap := rawList.(map[string]any)
	if got := listMap["bots"].([]store.Bot); len(got) != 0 {
		t.Fatalf("initial bots = %d, want 0", len(got))
	}

	// 导入预设（幂等且二次返回非 nil 空切片）
	res1, err := d.botPresets(ctx, nil)
	if err != nil {
		t.Fatalf("botPresets: %v", err)
	}
	m1 := res1.(map[string]any)
	if added := m1["added"].([]store.Bot); len(added) != 4 {
		t.Fatalf("added presets = %d, want 4", len(added))
	}
	res2, err := d.botPresets(ctx, nil)
	if err != nil {
		t.Fatalf("second botPresets: %v", err)
	}
	added2 := res2.(map[string]any)["added"].([]store.Bot)
	if added2 == nil || len(added2) != 0 {
		t.Fatalf("second presets added = %#v, want non-nil empty slice", added2)
	}
	// 跨语言预设去重：无论先按系统语言还是先按英文/中文导入，再按另一语言导入都不会重复插入 8 个
	crossPresets, _ := json.Marshal(map[string]any{
		"bots": []botSaveParams{
			{Name: errtext.MessageIn(errtext.ZH, "Architect"), Permission: store.BotPermReadOnly, Color: 0},
			{Name: "Architect", Permission: store.BotPermReadOnly, Color: 0},
			{Name: errtext.MessageIn(errtext.ZH, "Reviewer"), Permission: store.BotPermReadOnly, Color: 3},
			{Name: "Reviewer", Permission: store.BotPermReadOnly, Color: 3},
		},
	})
	resCross, err := d.botPresets(ctx, crossPresets)
	if err != nil {
		t.Fatalf("cross-locale botPresets: %v", err)
	}
	if addedCross := resCross.(map[string]any)["added"].([]store.Bot); len(addedCross) != 0 {
		t.Fatalf("cross-locale presets duplicated: added %+v", addedCross)
	}

	// 预设校验失败不应半截写入
	badPreset, _ := json.Marshal(map[string]any{
		"bots": []botSaveParams{
			{Name: "GoodTmp", Permission: store.BotPermAsk, Color: 0},
			{Name: "BadTmp", Permission: "invalid", Color: 0},
		},
	})
	if _, err := d.botPresets(ctx, badPreset); err == nil {
		t.Fatal("expected error for invalid preset batch")
	}
	if _, err := d.store.FindBot("GoodTmp"); err == nil {
		t.Fatal("failed preset batch wrote partial role")
	}

	// 自定义保存与名称冲突检查
	saveBytes, _ := json.Marshal(botSaveParams{
		Name:        "Ops Helper",
		Description: "Investigate incidents",
		Agent:       "antigravity",
		Model:       "gemini-4-neon",
		Effort:      "high",
		Permission:  store.BotPermReadOnly,
		Color:       5,
	})
	savedAny, err := d.botSave(ctx, saveBytes)
	if err != nil {
		t.Fatalf("botSave: %v", err)
	}
	saved := savedAny.(botSaveResult).Bot
	if saved.ID == "" || saved.Permission != store.BotPermReadOnly {
		t.Fatalf("unexpected saved role: %+v", saved)
	}

	// 校验边界：重名、非法权限、越界/负数色标、超 4000 字节描述、不存在 ID 更新
	for name, p := range map[string]botSaveParams{
		"dup":        {Name: "ops helper", Permission: store.BotPermAsk},
		"bad-perm":   {Name: "BadPerm", Permission: "root"},
		"neg-color":  {Name: "NegColor", Permission: store.BotPermAsk, Color: -1},
		"big-color":  {Name: "BigColor", Permission: store.BotPermAsk, Color: 6},
		"long-desc":  {Name: "LongDesc", Description: strings.Repeat("中", 1400), Permission: store.BotPermAsk},
		"missing-id": {ID: "role_nope", Name: "MissingID", Permission: store.BotPermAsk},
	} {
		b, _ := json.Marshal(p)
		if _, err := d.botSave(ctx, b); err == nil {
			t.Fatalf("case %s: expected error, got nil", name)
		}
	}

	// 按名字查询
	getBytes, _ := json.Marshal(map[string]string{"bot": "OPS HELPER"})
	gotAny, err := d.botGet(ctx, getBytes)
	if err != nil || gotAny.(store.Bot).ID != saved.ID {
		t.Fatalf("botGet = %+v, err=%v", gotAny, err)
	}

	// 删除
	delBytes, _ := json.Marshal(map[string]string{"id": saved.ID})
	if _, err := d.botDelete(ctx, delBytes); err != nil {
		t.Fatalf("botDelete: %v", err)
	}
	if _, err := d.botGet(ctx, getBytes); err == nil {
		t.Fatal("expected not found after delete")
	}
}

func makeTestRolePNG(t *testing.T, fill color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 64, 48))
	for y := 8; y < 40; y++ {
		for x := 16; x < 48; x++ {
			img.SetNRGBA(x, y, fill)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestRoleAvatarSavePreserveReplaceAndPrune(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	// 1. 通过 avatarPath 导入透明 PNG 头像
	img1Path := filepath.Join(t.TempDir(), "a.png")
	if err := os.WriteFile(img1Path, makeTestRolePNG(t, color.NRGBA{R: 220, G: 80, B: 60, A: 255}), 0o644); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(botSaveParams{
		Name:       "Designer",
		Permission: store.BotPermAsk,
		Color:      1,
		AvatarPath: img1Path,
	})
	res, err := d.botSave(ctx, b)
	if err != nil {
		t.Fatalf("save with avatarPath: %v", err)
	}
	r1 := res.(botSaveResult).Bot
	if !botavatar.ValidSHA(r1.Avatar) || !botavatar.Has(d.cfg.Home, r1.Avatar) {
		t.Fatalf("saved avatar invalid or missing: %q", r1.Avatar)
	}
	// 确认保留透明像素
	rawSaved, err := botavatar.Read(d.cfg.Home, r1.Avatar)
	if err != nil {
		t.Fatalf("read saved avatar: %v", err)
	}
	dec, _, err := image.Decode(bytes.NewReader(rawSaved))
	if err != nil {
		t.Fatalf("decode saved avatar: %v", err)
	}
	if _, _, _, alpha := dec.At(0, 0).RGBA(); alpha != 0 {
		t.Fatalf("expected transparent corner, got alpha=%d", alpha)
	}

	// 关联到活跃群聊成员，验证 DiscussionSummaries 带出 Avatar 且改头像推进版本号
	disc := store.Discussion{Key: "d_avatar", Title: "Avatar Room", Status: store.DiscussionActive, CreatedAt: time.Now()}
	if _, err := d.store.CreateDiscussion(disc, ""); err != nil {
		t.Fatal(err)
	}
	mem := store.Member{ID: store.NewID("dmb_"), Discussion: disc.Key, Name: r1.Name, Agent: "claude", BotID: r1.ID, WorkspaceID: "w1", CreatedAt: time.Now()}
	if _, _, err := d.store.AddMemberOnce(mem, ""); err != nil {
		t.Fatal(err)
	}
	seqBefore, err := d.store.DiscussionSeq()
	if err != nil {
		t.Fatal(err)
	}
	sums, err := d.store.DiscussionSummaries()
	if err != nil || len(sums) != 1 || len(sums[0].MemberList) != 1 || sums[0].MemberList[0].Avatar != r1.Avatar {
		t.Fatalf("summaries before replace = %+v (err=%v)", sums, err)
	}

	// 2. 仅修改名称且不传任何头像字段时，保留原头像不丢失
	b, _ = json.Marshal(botSaveParams{
		ID:         r1.ID,
		Name:       "Lead Designer",
		Permission: store.BotPermAsk,
		Color:      1,
	})
	res, err = d.botSave(ctx, b)
	if err != nil {
		t.Fatalf("save preserving avatar: %v", err)
	}
	if got := res.(botSaveResult).Bot.Avatar; got != r1.Avatar {
		t.Fatalf("avatar lost on name-only edit: got %q want %q", got, r1.Avatar)
	}

	// 3. 复用同一份头像建第二个角色，然后更换第一个角色头像（通过 avatarData）
	b, _ = json.Marshal(botSaveParams{
		Name:       "Designer Copy",
		Permission: store.BotPermAsk,
		Color:      2,
		Avatar:     r1.Avatar,
	})
	resCopy, err := d.botSave(ctx, b)
	if err != nil {
		t.Fatalf("save copy with shared avatar: %v", err)
	}
	rCopy := resCopy.(botSaveResult).Bot
	if rCopy.Avatar != r1.Avatar {
		t.Fatalf("copy avatar = %q, want %q", rCopy.Avatar, r1.Avatar)
	}

	img2 := makeTestRolePNG(t, color.NRGBA{R: 40, G: 140, B: 230, A: 255})
	b, _ = json.Marshal(botSaveParams{
		ID:         r1.ID,
		Name:       "Lead Designer",
		Permission: store.BotPermAsk,
		Color:      1,
		AvatarData: img2,
	})
	res, err = d.botSave(ctx, b)
	if err != nil {
		t.Fatalf("replace avatar via data: %v", err)
	}
	r2 := res.(botSaveResult).Bot
	if r2.Avatar == "" || r2.Avatar == r1.Avatar {
		t.Fatalf("expected new avatar sha, got %q", r2.Avatar)
	}
	// 旧图仍被 rCopy 引用，不能误删
	if !botavatar.Has(d.cfg.Home, r1.Avatar) || !botavatar.Has(d.cfg.Home, r2.Avatar) {
		t.Fatalf("shared avatar pruned prematurely: old=%v new=%v", botavatar.Has(d.cfg.Home, r1.Avatar), botavatar.Has(d.cfg.Home, r2.Avatar))
	}
	if seqAfter, err := d.store.DiscussionSeq(); err != nil || seqAfter <= seqBefore {
		t.Fatalf("expected disc_meta.seq to advance on role avatar change (before=%d after=%d err=%v)", seqBefore, seqAfter, err)
	}

	// 4. 移除 r1 头像后，r2.Avatar 变成孤儿文件被自动清理
	b, _ = json.Marshal(botSaveParams{
		ID:           r1.ID,
		Name:         "Lead Designer",
		Permission:   store.BotPermAsk,
		Color:        1,
		AvatarRemove: true,
	})
	res, err = d.botSave(ctx, b)
	if err != nil {
		t.Fatalf("remove avatar: %v", err)
	}
	if res.(botSaveResult).Bot.Avatar != "" {
		t.Fatalf("expected empty avatar after remove")
	}
	if botavatar.Has(d.cfg.Home, r2.Avatar) {
		t.Fatalf("orphan avatar %s was not pruned", r2.Avatar)
	}

	// 5. 删除 rCopy 后，r1.Avatar 不再被任何角色引用而被清理
	delBytes, _ := json.Marshal(map[string]string{"id": rCopy.ID})
	if _, err := d.botDelete(ctx, delBytes); err != nil {
		t.Fatalf("delete copy: %v", err)
	}
	if botavatar.Has(d.cfg.Home, r1.Avatar) {
		t.Fatalf("deleted role avatar %s was not pruned", r1.Avatar)
	}
}

func TestTerminalCreateWithRoleAndBrief(t *testing.T) {
	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}
	ctx := context.Background()

	// 在 PATH 中放一个假 claude 脚本，确保 PTY 可立即启动且保持存活供 hook 校验
	binDir := t.TempDir()
	fakeClaude := filepath.Join(binDir, "claude")
	if err := os.WriteFile(fakeClaude, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	role, err := d.store.SaveBot(store.Bot{
		Name:        "Security Auditor",
		Description: "Audit concurrency and boundary risks without editing files.",
		Agent:       "claude",
		Model:       "claude-opus-5-5",
		Effort:      "high",
		Permission:  store.BotPermReadOnly,
		Color:       3,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. botId 与 command 互斥
	rawBad, _ := json.Marshal(map[string]any{"workspace": w.ID, "botId": role.ID, "command": []string{"/bin/sh"}})
	if _, err := d.terminalCreate(ctx, rawBad); err == nil || !strings.Contains(err.Error(), "bot and command are exclusive") {
		t.Fatalf("expected exclusive error, got %v", err)
	}

	// 2. 不存在的机器人报 not found
	rawMissing, _ := json.Marshal(map[string]any{"workspace": w.ID, "botId": "bot_missing"})
	if _, err := d.terminalCreate(ctx, rawMissing); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected not found error, got %v", err)
	}

	// 3. 以全局机器人启动独立终端：保留 BotID、写入只读隔离参数与数据库记录，并在 SessionStart 返回机器人说明
	rawOK, _ := json.Marshal(map[string]any{"workspace": w.ID, "botId": role.ID})
	res, err := d.terminalCreate(ctx, rawOK)
	if err != nil {
		t.Fatalf("terminalCreate(botId): %v", err)
	}
	info := res.(terminalInfo)
	if info.BotID != role.ID || info.Agent != "claude" {
		t.Fatalf("terminalInfo = %+v, want botId=%s agent=claude", info, role.ID)
	}
	cmdStr := strings.Join(info.Command, " ")
	if !strings.Contains(cmdStr, "claude-opus-5-5") || !strings.Contains(cmdStr, "--effort 'high'") || !strings.Contains(cmdStr, "--disallowedTools") {
		t.Fatalf("bot launch command missing model/effort/readonly flags: %q", cmdStr)
	}
	stored, err := d.store.TerminalResume(info.ID)
	if err != nil || stored.BotID != role.ID {
		t.Fatalf("stored TerminalResume = %+v, %v; want botId=%s", stored, err, role.ID)
	}

	s := d.liveSession(info.ID)
	if s == nil {
		t.Fatal("live session missing")
	}
	brief := d.sessionBrief(ctx, s, hookEventParams{
		Agent:   "claude",
		Event:   "SessionStart",
		Payload: json.RawMessage(`{"source":"startup","session_id":"sid-role-1"}`),
	})
	if !strings.Contains(brief, "Active Posse Bot: Security Auditor") ||
		!strings.Contains(brief, "read-only") ||
		!strings.Contains(brief, "Audit concurrency and boundary risks") {
		t.Fatalf("unexpected bot SessionStart brief: %q", brief)
	}
}

func TestRoleBuiltInWinkfoldAvatarAndFetchRPC(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	const ref = "wf:blocks/cheeky-bleb"
	b, _ := json.Marshal(botSaveParams{
		Name:       "Block Bot",
		Permission: store.BotPermAsk,
		Color:      0,
		Avatar:     ref,
	})
	res, err := d.botSave(ctx, b)
	if err != nil {
		t.Fatalf("save built-in avatar: %v", err)
	}
	bot := res.(botSaveResult).Bot
	if bot.Avatar != ref {
		t.Fatalf("bot.Avatar = %q, want %q", bot.Avatar, ref)
	}

	// 非法内置引用应被拒绝
	bad, _ := json.Marshal(botSaveParams{
		ID:         bot.ID,
		Name:       "Block Bot",
		Permission: store.BotPermAsk,
		Color:      0,
		Avatar:     "wf:blocks/does-not-exist",
	})
	if _, err := d.botSave(ctx, bad); err == nil {
		t.Fatal("invalid built-in avatar accepted")
	}

	// 切换到自定义 PNG 后，bot.avatar RPC 应能按 sha 返回图片字节
	img := makeTestRolePNG(t, color.NRGBA{R: 12, G: 180, B: 90, A: 255})
	b, _ = json.Marshal(botSaveParams{
		ID:         bot.ID,
		Name:       "Block Bot",
		Permission: store.BotPermAsk,
		Color:      0,
		AvatarData: img,
	})
	res, err = d.botSave(ctx, b)
	if err != nil {
		t.Fatalf("replace with png: %v", err)
	}
	sha := res.(botSaveResult).Bot.Avatar
	req, _ := json.Marshal(map[string]any{"sha": sha})
	fetched, err := d.botAvatar(ctx, req)
	if err != nil {
		t.Fatalf("botAvatar(%q): %v", sha, err)
	}
	gotMap := fetched.(map[string]any)
	if len(gotMap["data"].([]byte)) == 0 {
		t.Fatal("botAvatar returned empty data")
	}
}

func TestRoleSavePreservesAllowedMCPServers(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	allow := []string{"analytics-lab"}
	b, _ := json.Marshal(botSaveParams{
		Name:              "猎荒者测试",
		Permission:        store.BotPermAsk,
		AllowedMCPServers: &allow,
	})
	res, err := d.botSave(ctx, b)
	if err != nil {
		t.Fatalf("botSave create: %v", err)
	}
	bot := res.(botSaveResult).Bot
	if len(bot.AllowedMCPServers) != 1 || bot.AllowedMCPServers[0] != "analytics-lab" {
		t.Fatalf("AllowedMCPServers = %v, want [analytics-lab]", bot.AllowedMCPServers)
	}
	pol, ok, err := agent.LoadBotPolicy(d.cfg.Home, bot.ID)
	if err != nil || !ok || len(pol.AllowedMCPServers) != 1 || pol.AllowedMCPServers[0] != "analytics-lab" {
		t.Fatalf("policy snapshot = (%+v, %v, %v), want [analytics-lab]", pol, ok, err)
	}

	// 未传 allowedMcpServers（模拟桌面表单仅修改描述）时必须保留原白名单
	b2, _ := json.Marshal(botSaveParams{
		ID:          bot.ID,
		Name:        bot.Name,
		Description: "updated desc",
		Permission:  store.BotPermAsk,
	})
	res2, err := d.botSave(ctx, b2)
	if err != nil {
		t.Fatalf("botSave update without mcp: %v", err)
	}
	bot2 := res2.(botSaveResult).Bot
	if len(bot2.AllowedMCPServers) != 1 || bot2.AllowedMCPServers[0] != "analytics-lab" {
		t.Fatalf("omitted AllowedMCPServers wiped existing allowlist: %v", bot2.AllowedMCPServers)
	}

	// 显式传空数组才清空
	empty := []string{}
	b3, _ := json.Marshal(botSaveParams{
		ID:                bot.ID,
		Name:              bot.Name,
		Permission:        store.BotPermAsk,
		AllowedMCPServers: &empty,
	})
	res3, err := d.botSave(ctx, b3)
	if err != nil {
		t.Fatalf("botSave clear mcp: %v", err)
	}
	if len(res3.(botSaveResult).Bot.AllowedMCPServers) != 0 {
		t.Fatalf("expected empty AllowedMCPServers after explicit clear, got %v", res3.(botSaveResult).Bot.AllowedMCPServers)
	}
}
