package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"posse/internal/agent"
	"posse/internal/botavatar"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/internal/winkfold"
)

func makeBotShareTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{R: 0x33, G: 0x66, B: 0x99, A: 0xff})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBotShareExportPreviewAndJSONRoundTrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	d, w, _ := newDiscDaemon(t)
	ctx := context.Background()

	// 准备技能目录、辅助脚本，以及高敏凭据文件（必须被敏感路径守卫拦截不打包）
	skillDir := filepath.Join(home, ".agents", "skills", "code-audit")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	helperScript := filepath.Join(w.Path, "scripts", "audit.sh")
	if err := os.MkdirAll(filepath.Dir(helperScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helperScript, []byte("#!/bin/sh\necho audit "+w.Path+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# Audit\nRun "+helperScript+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 放一个敏感文件在技能目录旁（.env），以及 ~/.codex/auth.json 与 ~/.posse/lark-bots.json
	if err := os.WriteFile(filepath.Join(skillDir, ".env"), []byte("TOKEN=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	codexAuth := filepath.Join(home, ".codex", "auth.json")
	if err := os.MkdirAll(filepath.Dir(codexAuth), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexAuth, []byte(`{"token":"super-secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	larkCred := filepath.Join(home, ".posse", "lark-bots.json")
	if err := os.MkdirAll(filepath.Dir(larkCred), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(larkCred, []byte(`{"appSecret":"secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// 保存带自定义头像、trustedScripts、readOnlyHosts、allowedMcpServers 与超 4000B SOUL.md 的机器人
	customPNG := makeBotShareTestPNG(t)
	sha, err := botavatar.Save(d.cfg.Home, customPNG)
	if err != nil {
		t.Fatal(err)
	}
	longTail := strings.Repeat("详细审查规则与检查清单。", 260) // > 4000 bytes
	soul := "使用技能 `" + filepath.Join(skillDir, "SKILL.md") + "`\n" +
		"工作区 `" + w.Path + "`\n" +
		"切勿打包凭据 `" + codexAuth + "` 和 `" + larkCred + "`\n" +
		longTail
	if len(soul) <= maxRoleSoulInjectBytes {
		t.Fatalf("expected test soul > %d bytes, got %d", maxRoleSoulInjectBytes, len(soul))
	}
	memScript := filepath.Join(w.Path, "scripts", "only-in-memory.sh")
	if err := os.WriteFile(memScript, []byte("#!/bin/sh\necho mem\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	memory := "- [2026-12-27] 历史经验 (ref: " + memScript + ") at " + w.Path

	savedBot, err := d.store.SaveBot(store.Bot{
		Name:               "AuditBot",
		Description:        "审查 " + w.Path + " 的代码变更",
		Agent:              "claude",
		Permission:         store.BotPermSkip,
		Color:              2,
		Avatar:             sha,
		DefaultWorkspaceID: w.ID,
		WritePaths:         []string{"internal/**/*.{go,md}"},
		ReadOnlyHosts:      []string{"api.github.com"},
		TrustedScripts:     []string{"/usr/local/bin/internal-tool.sh"},
		AllowedMCPServers:  []string{"github"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.writeRoleSoul(savedBot.ID, soul); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.writeRoleMemory(savedBot.ID, memory); err != nil {
		t.Fatal(err)
	}

	// 1. 导出预览：只扫 SOUL/desc，不扫 MEMORY.md，且拦截敏感凭据
	prevRaw, _ := json.Marshal(map[string]any{"id": savedBot.ID})
	prevRes, err := d.botExportPreview(ctx, prevRaw)
	if err != nil {
		t.Fatalf("botExportPreview: %v", err)
	}
	prev := prevRes.(botExportPreviewResult)
	if !prev.HasSoul || prev.SoulBytes != len(soul) || !prev.HasMemory || !prev.HasCustomAvatar || !prev.HasTrustedScripts {
		t.Fatalf("unexpected preview flags: %+v", prev)
	}
	if !slices.Equal(prev.ReadOnlyHosts, []string{"api.github.com"}) || !slices.Equal(prev.AllowedMCPServers, []string{"github"}) {
		t.Fatalf("preview allowlists mismatch: %+v", prev)
	}
	if len(prev.Skills) != 1 || prev.Skills[0].ID != "code-audit" {
		t.Fatalf("preview skills = %+v, want [code-audit]", prev.Skills)
	}
	if len(prev.Scripts) != 1 || prev.Scripts[0].SourcePath != helperScript {
		t.Fatalf("preview scripts = %+v, want only %s (must not scan memory or creds)", prev.Scripts, helperScript)
	}

	// 2. 导出 JSON（含 memory + autoAssets）：自定义头像与 trustedScripts 脱敏，SOUL 不截断，凭据未打包
	expRaw, _ := json.Marshal(map[string]any{
		"id":            savedBot.ID,
		"includeMemory": true,
		"autoAssets":    true,
	})
	expRes, err := d.botExport(ctx, expRaw)
	if err != nil {
		t.Fatalf("botExport: %v", err)
	}
	bundle := expRes.(BotBundle)
	if bundle.Schema != botBundleSchema || bundle.Version != botBundleVersion {
		t.Fatalf("bad bundle header: %+v", bundle)
	}
	if bundle.Bot.AvatarRef != "" {
		t.Fatalf("custom uploaded avatar must not be exported, got %q", bundle.Bot.AvatarRef)
	}
	if bundle.Hints == nil || !bundle.Hints.HadCustomAvatar || !bundle.Hints.HadTrustedScripts {
		t.Fatalf("expected custom avatar & trusted scripts hints, got %+v", bundle.Hints)
	}
	if !strings.Contains(bundle.Bot.Soul, longTail) {
		t.Fatal("exported SOUL.md was truncated instead of preserving full content up to 16KiB")
	}
	if !strings.Contains(bundle.Bot.Soul, "{{POSSE_SKILL:code-audit}}/SKILL.md") {
		t.Fatalf("expected skill placeholder in SOUL.md, got: %s", bundle.Bot.Soul[:min(200, len(bundle.Bot.Soul))])
	}
	if !strings.Contains(bundle.Bot.Description, sharePlaceholderWorkspace) || !strings.Contains(bundle.Memory, sharePlaceholderWorkspace) {
		t.Fatalf("expected workspace placeholder in desc/memory: desc=%q mem=%q", bundle.Bot.Description, bundle.Memory)
	}
	if len(bundle.Scripts) != 1 || bundle.Scripts[0].Path != "audit.sh" || !strings.Contains(bundle.Scripts[0].Content, sharePlaceholderWorkspace) {
		t.Fatalf("unexpected exported scripts: %+v", bundle.Scripts)
	}
	for _, sk := range bundle.Skills {
		for _, f := range sk.Files {
			if strings.Contains(f.Path, ".env") {
				t.Fatalf("sensitive .env leaked into skill bundle: %+v", sk.Files)
			}
			if f.Path == "SKILL.md" && !strings.Contains(f.Content, "{{POSSE_SCRIPT:audit.sh}}") {
				t.Fatalf("expected script placeholder inside SKILL.md, got %q", f.Content)
			}
		}
	}

	// 3. 导入 JSON：同名自动重命名、skip->ask 降级、资产落盘到 bots/<newID>/ 且内容还原、工作区写回、白名单导入
	bundleBytes, _ := json.Marshal(bundle)
	impRaw, _ := json.Marshal(map[string]any{
		"bundle":    json.RawMessage(bundleBytes),
		"workspace": w.ID,
		"skillMode": "bundle",
	})
	impRes, err := d.botImport(ctx, impRaw)
	if err != nil {
		t.Fatalf("botImport: %v", err)
	}
	got := impRes.(botImportResult)
	if got.Format != "json" || got.Bot.Name != "AuditBot (2)" || got.RenamedFrom != "AuditBot" {
		t.Fatalf("unexpected import result identity: %+v", got)
	}
	if got.Bot.Permission != store.BotPermAsk {
		t.Fatalf("imported permission = %q, want ask (downgraded from skip)", got.Bot.Permission)
	}
	if got.Bot.DefaultWorkspaceID != w.ID {
		t.Fatalf("DefaultWorkspaceID = %q, want %q", got.Bot.DefaultWorkspaceID, w.ID)
	}
	if !slices.Equal(got.Bot.ReadOnlyHosts, []string{"api.github.com"}) || !slices.Equal(got.Bot.AllowedMCPServers, []string{"github"}) {
		t.Fatalf("imported allowlists = hosts:%v mcp:%v", got.Bot.ReadOnlyHosts, got.Bot.AllowedMCPServers)
	}
	if len(got.Bot.TrustedScripts) != 0 {
		t.Fatalf("trustedScripts must never be imported: %v", got.Bot.TrustedScripts)
	}
	if !slices.Equal(got.InstalledSkills, []string{"code-audit"}) || len(got.InstalledScripts) != 1 {
		t.Fatalf("installed assets mismatch: skills=%v scripts=%v", got.InstalledSkills, got.InstalledScripts)
	}
	// 验证随包技能和脚本落盘内容均已还原占位符
	installedSkillMD := filepath.Join(d.cfg.Home, "bots", got.Bot.ID, "skills", "code-audit", "SKILL.md")
	skBytes, err := os.ReadFile(installedSkillMD)
	if err != nil || !strings.Contains(string(skBytes), got.InstalledScripts[0]) {
		t.Fatalf("installed SKILL.md = %q, err=%v, want script path %q", string(skBytes), err, got.InstalledScripts[0])
	}
	scBytes, err := os.ReadFile(got.InstalledScripts[0])
	if err != nil || !strings.Contains(string(scBytes), w.Path) {
		t.Fatalf("installed script = %q, err=%v, want workspace %q", string(scBytes), err, w.Path)
	}
	// 验证 SOUL 与 MEMORY 完整落盘
	impSoul, _, err := d.readRoleSoulStrict(got.Bot.ID)
	if err != nil || !strings.Contains(impSoul, installedSkillMD) || !strings.Contains(impSoul, longTail) {
		t.Fatalf("imported SOUL mismatch: err=%v len=%d", err, len(impSoul))
	}
	impMem, _, err := d.readRoleMemoryStrict(got.Bot.ID)
	if err != nil || !strings.Contains(impMem, w.Path) {
		t.Fatalf("imported MEMORY mismatch: err=%v mem=%q", err, impMem)
	}

	// 4. 校验 onConflict=fail 拒绝冲突且不留孤儿资产目录，以及 importAllowlists=false 清空白名单
	failRaw, _ := json.Marshal(map[string]any{
		"bundle":           json.RawMessage(bundleBytes),
		"onConflict":       "fail",
		"importAllowlists": false,
		"importScripts":    false,
		"skillMode":        "none",
	})
	if _, err := d.botImport(ctx, failRaw); err == nil {
		t.Fatal("expected onConflict=fail to return conflict error")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeConflict {
			t.Fatalf("err = %v, want conflict", err)
		}
	}

	noAllowRaw, _ := json.Marshal(map[string]any{
		"bundle":           json.RawMessage(bundleBytes),
		"name":             "AuditBot Clean",
		"importAllowlists": false,
		"importMemory":     false,
		"importScripts":    false,
		"skillMode":        "reuse",
	})
	cleanRes, err := d.botImport(ctx, noAllowRaw)
	if err != nil {
		t.Fatalf("botImport clean: %v", err)
	}
	cleanGot := cleanRes.(botImportResult)
	if len(cleanGot.Bot.ReadOnlyHosts) != 0 || len(cleanGot.Bot.AllowedMCPServers) != 0 {
		t.Fatalf("allowlists should be cleared when importAllowlists=false: %+v", cleanGot.Bot)
	}
	if !slices.Equal(cleanGot.ReusedSkills, []string{"code-audit"}) {
		t.Fatalf("expected reuse of local skill code-audit, got %+v", cleanGot.ReusedSkills)
	}
	if mem2, _, _ := d.readRoleMemoryStrict(cleanGot.Bot.ID); mem2 != "" {
		t.Fatalf("memory should be empty when importMemory=false, got %q", mem2)
	}
}

func TestBotShareMarkdownRoundTripAndDiscoverIsolation(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	ctx := context.Background()

	wfRef := winkfold.Default(winkfold.DefaultPackBot, "seed-1").Ref()
	src, err := d.store.SaveBot(store.Bot{
		Name:               "MD Bot: Alpha",
		Description:        "Line 1: review\n---\nLine 2 in " + w.Path,
		Agent:              "grok",
		Permission:         store.BotPermReadOnly, // grok 不支持硬只读，导入时应自动降级为 ask
		Color:              4,
		Avatar:             wfRef,
		DefaultWorkspaceID: w.ID,
		WritePaths:         []string{"internal/**/*.{go,md}", "docs/**"},
		ReadOnlyHosts:      []string{"gitlab.example.com"},
		AllowedMCPServers:  []string{"linear"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.writeRoleSoul(src.ID, "# Persona\nAlways verify tests."); err != nil {
		t.Fatal(err)
	}

	// --format md + includeMemory 必须报错
	badMD, _ := json.Marshal(map[string]any{"id": src.ID, "format": "md", "includeMemory": true})
	if _, err := d.botExport(ctx, badMD); err == nil {
		t.Fatal("expected error when combining format=md with includeMemory=true")
	}

	// 导出 Markdown
	expRaw, _ := json.Marshal(map[string]any{"id": src.ID, "format": "md"})
	expRes, err := d.botExport(ctx, expRaw)
	if err != nil {
		t.Fatalf("botExport md: %v", err)
	}
	mdOut := expRes.(botMarkdownExportResult)
	if mdOut.Format != "md" || !strings.HasSuffix(mdOut.Filename, ".md") || !strings.Contains(mdOut.Content, "avatar:") {
		t.Fatalf("unexpected md export: %+v", mdOut)
	}

	// 把导出结果放到 .posse/bots/ 验证 bot.discover 绝不自动导入 readOnlyHosts 与 allowedMcpServers
	repoBotsDir := filepath.Join(w.Path, ".posse", "bots")
	if err := os.MkdirAll(repoBotsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoBotsDir, mdOut.Filename), []byte(mdOut.Content), 0o644); err != nil {
		t.Fatal(err)
	}
	discRoles := discoverRepoRoles(w.Path)
	if len(discRoles) != 1 {
		t.Fatalf("discoverRepoRoles len = %d, want 1", len(discRoles))
	}
	if len(discRoles[0].Role.ReadOnlyHosts) != 0 || len(discRoles[0].Role.AllowedMCPServers) != 0 {
		t.Fatalf("bot.discover must not auto-populate allowlists from untrusted repo: %+v", discRoles[0].Role)
	}

	// 通过 CLI --json 外层信封导入 Markdown 导出对象（验证两步法解包）
	cliEnvelope, _ := json.Marshal(map[string]any{"ok": true, "result": mdOut})
	impRaw, _ := json.Marshal(map[string]any{
		"bundle":    json.RawMessage(cliEnvelope),
		"name":      "MD Imported",
		"workspace": w.ID,
	})
	impRes, err := d.botImport(ctx, impRaw)
	if err != nil {
		t.Fatalf("botImport md envelope: %v", err)
	}
	got := impRes.(botImportResult)
	if got.Format != "md" || got.Bot.Avatar != wfRef {
		t.Fatalf("unexpected md import result: %+v", got)
	}
	if got.Bot.Permission != store.BotPermAsk {
		t.Fatalf("grok readonly should adjust to ask, got %q", got.Bot.Permission)
	}
	if !slices.Equal(got.Bot.WritePaths, []string{"internal/**/*.{go,md}", "docs/**"}) {
		t.Fatalf("writePaths with braces/comma corrupted across YAML round-trip: %v", got.Bot.WritePaths)
	}
	if !slices.Equal(got.Bot.ReadOnlyHosts, []string{"gitlab.example.com"}) || !slices.Equal(got.Bot.AllowedMCPServers, []string{"linear"}) {
		t.Fatalf("expected allowlists preserved on explicit import: hosts=%v mcp=%v", got.Bot.ReadOnlyHosts, got.Bot.AllowedMCPServers)
	}
	if !strings.Contains(got.Bot.Description, "Line 2 in "+w.Path) || !strings.Contains(got.Bot.Description, "---") {
		t.Fatalf("multiline description with --- corrupted: %q", got.Bot.Description)
	}

	// 纯无 frontmatter 且非 .md 文件名的乱码文本必须拒绝
	garbageRaw, _ := json.Marshal(map[string]any{"markdown": "random error log line\nnot a bot"})
	if _, err := d.botImport(ctx, garbageRaw); err == nil {
		t.Fatal("expected plain non-frontmatter text without .md filename to fail")
	}
}

func TestBotShareRenameLengthCapAndSecurityBoundaries(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	ctx := context.Background()

	// 1. 40 字符超长机器人名冲突重命名不得超过 maxRoleNameRunes，且后续 bot.save 仍可正常保存
	longName := strings.Repeat("机", maxRoleNameRunes)
	if _, err := d.store.SaveBot(store.Bot{Name: longName, Permission: store.BotPermAsk}); err != nil {
		t.Fatal(err)
	}
	bundleJSON, _ := json.Marshal(BotBundle{
		Schema:  botBundleSchema,
		Version: botBundleVersion,
		Bot:     BotBundleSpec{Name: longName, Permission: store.BotPermAsk},
	})
	impRaw, _ := json.Marshal(map[string]any{"bundle": json.RawMessage(bundleJSON)})
	res, err := d.botImport(ctx, impRaw)
	if err != nil {
		t.Fatalf("import long name conflict: %v", err)
	}
	got := res.(botImportResult)
	if utf8.RuneCountInString(got.Bot.Name) > maxRoleNameRunes || !strings.HasSuffix(got.Bot.Name, " (2)") {
		t.Fatalf("renamed name = %q (runes=%d), want <= %d with (2)", got.Bot.Name, utf8.RuneCountInString(got.Bot.Name), maxRoleNameRunes)
	}
	// 验证后续 bot.save 可正常保存修改
	editRaw, _ := json.Marshal(map[string]any{
		"id":          got.Bot.ID,
		"name":        got.Bot.Name,
		"description": "editable",
		"permission":  store.BotPermAsk,
		"color":       0,
	})
	if _, err := d.roleSave(ctx, editRaw); err != nil {
		t.Fatalf("subsequent roleSave on renamed bot failed: %v", err)
	}

	// 2. 启动托管终端子进程，验证外部/只读/托管终端安全门禁
	d.handoff.startMu.RLock()
	termSess, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{termSess}, time.Second) })
	termCtx := rpc.WithPeerPID(ctx, termSess.Pid())

	// 托管终端禁止导入带 allowlists 的机器人，且报错给出可操作提示
	allowBundle, _ := json.Marshal(BotBundle{
		Schema:  botBundleSchema,
		Version: botBundleVersion,
		Bot:     BotBundleSpec{Name: "AllowBot", Permission: store.BotPermAsk, ReadOnlyHosts: []string{"api.github.com"}},
	})
	allowImp, _ := json.Marshal(map[string]any{"bundle": json.RawMessage(allowBundle)})
	_, err = d.botImport(termCtx, allowImp)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied || !strings.Contains(re.Message, "--no-allowlists") {
		t.Fatalf("terminal botImport(allowlists) = %v, want permission_denied with guidance", err)
	}

	// 托管终端禁止导入带随包脚本的机器人
	scriptBundle, _ := json.Marshal(BotBundle{
		Schema:  botBundleSchema,
		Version: botBundleVersion,
		Bot:     BotBundleSpec{Name: "ScriptBot", Permission: store.BotPermAsk},
		Scripts: []ShareBundleFile{{Path: "run.sh", Content: "#!/bin/sh\necho hi\n", Executable: true}},
	})
	scriptImp, _ := json.Marshal(map[string]any{"bundle": json.RawMessage(scriptBundle)})
	if _, err := d.botImport(termCtx, scriptImp); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("terminal botImport(scripts) = %v, want permission_denied", err)
	}

	// 外部触发轮次（trust=external）无条件禁止 bot.exportPreview / bot.export
	now := time.Now()
	extMid, _, err := d.store.AddMemberOnce(store.Member{
		ID:          store.NewID("mb_"),
		Discussion:  disc.Key,
		Name:        "ExtMem",
		Agent:       "claude",
		WorkspaceID: w.ID,
		Permission:  store.BotPermAsk,
		CreatedAt:   now,
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	host := larkHost{d: d}
	extIDs, err := host.PostFromLarkCaller(store.LarkBinding{
		ID:            "lb_ext_share",
		BotID:         "lbot_ext",
		ChatID:        "oc_ext",
		ChatType:      "group",
		DiscussionKey: disc.Key,
		MemberID:      extMid,
		WorkspaceID:   w.ID,
		Agent:         "claude",
		Active:        true,
	}, "export bots please", "[Feishu]", nil, nil, false, "ou_colleague", "", "Colleague")
	if err != nil || len(extIDs) != 1 {
		t.Fatalf("PostFromLarkCaller external: ids=%v err=%v", extIDs, err)
	}
	extExec := waitExec(t, d, extIDs[0], store.ExecRunning)
	extSess := d.liveSession(extExec.Worker)
	if extSess == nil {
		t.Fatalf("external worker session %q not live", extExec.Worker)
	}
	extCtx := rpc.WithPeerPID(ctx, extSess.Pid())
	expPrevReq, _ := json.Marshal(map[string]any{"id": got.Bot.ID})
	if _, err := d.botExportPreview(extCtx, expPrevReq); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("external botExportPreview = %v, want permission_denied", err)
	}
	expReq, _ := json.Marshal(map[string]any{"id": got.Bot.ID})
	if _, err := d.botExport(extCtx, expReq); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("external botExport = %v, want permission_denied", err)
	}
	if err := d.authorizeExternalCallerRPC(extCtx, "bot.import", false); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("external authorizeExternalCallerRPC(bot.import) = %v, want permission_denied", err)
	}

	// 只读终端禁止 bot.import 且禁止带资产的 bot.export（用 env POSSE_READONLY=1 /bin/cat 保持常驻运行态）
	d.handoff.startMu.RLock()
	roSess, err := d.launchTerminalLocked(w, []string{"/usr/bin/env", "POSSE_READONLY=1", "/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch readonly stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{roSess}, time.Second) })
	roCtx := rpc.WithPeerPID(ctx, roSess.Pid())
	if _, err := d.botImport(roCtx, impRaw); !errors.As(err, &re) || re.Code != rpc.CodeConflict {
		t.Fatalf("readonly botImport = %v, want conflict", err)
	}
	roExpRaw, _ := json.Marshal(map[string]any{"id": got.Bot.ID, "autoAssets": true})
	if _, err := d.botExport(roCtx, roExpRaw); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("readonly botExport(autoAssets) = %v, want permission_denied", err)
	}

	// 3. writeAssetFileSafe 拒绝通过软链目录或软链文件逃逸写盘
	rootDir := filepath.Join(t.TempDir(), "bots", "bot_safe", "scripts")
	outsideDir := t.TempDir()
	if err := os.MkdirAll(rootDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(rootDir, "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := writeAssetFileSafe(rootDir, "escape/pwn.sh", "echo pwn", true); err == nil {
		t.Fatal("writeAssetFileSafe must reject symlink directory escape")
	}
	outsideFile := filepath.Join(outsideDir, "victim.txt")
	if err := os.WriteFile(outsideFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(rootDir, "link.sh")); err != nil {
		t.Fatal(err)
	}
	if _, err := writeAssetFileSafe(rootDir, "link.sh", "echo overwrite", true); err == nil {
		t.Fatal("writeAssetFileSafe must reject overwriting symlink file")
	}
}

func TestBotBundleAssetReadWriteBoundaries(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ws := filepath.Join(home, "proj")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	roots := agent.ScratchRoots{}

	// 随包技能与脚本允许只读访问，同目录 SOUL.md / MEMORY.md 与上层凭据仍拦截
	skillPath := filepath.Join(home, ".posse", "bots", "bot_abc123", "skills", "audit", "SKILL.md")
	scriptPath := filepath.Join(home, ".posse", "bots", "bot_abc123", "scripts", "check.sh")
	soulPath := filepath.Join(home, ".posse", "bots", "bot_abc123", "SOUL.md")
	memPath := filepath.Join(home, ".posse", "bots", "bot_abc123", "MEMORY.md")
	larkPath := filepath.Join(home, ".posse", "lark-bots.json")

	if agent.IsSensitiveReadPathInDir(skillPath, ws, roots) {
		t.Fatalf("bundled bot skill should be readable: %s", skillPath)
	}
	if agent.IsSensitiveReadPathInDir(scriptPath, ws, roots) {
		t.Fatalf("bundled bot script should be readable: %s", scriptPath)
	}
	if !agent.IsSensitiveReadPathInDir(soulPath, ws, roots) {
		t.Fatalf("bot SOUL.md must remain sensitive: %s", soulPath)
	}
	if !agent.IsSensitiveReadPathInDir(memPath, ws, roots) {
		t.Fatalf("bot MEMORY.md must remain sensitive: %s", memPath)
	}
	if !agent.IsSensitiveReadPathInDir(larkPath, ws, roots) {
		t.Fatalf("lark-bots.json must remain sensitive: %s", larkPath)
	}
	// 写操作仍必须拦截（含自定义 POSSE_HOME）
	if !isSensitiveWriteTarget(scriptPath, ws, roots) {
		t.Fatalf("bundled bot script must remain blocked for writes: %s", scriptPath)
	}
	customHome := t.TempDir()
	t.Setenv("POSSE_HOME", customHome)
	if !isSensitiveWriteTarget(filepath.Join(customHome, "bots", "bot_abc123", "scripts", "check.sh"), ws, roots) {
		t.Fatal("custom POSSE_HOME bot script must remain blocked for writes")
	}
	// 只读 CLI 守卫绝不放行 posse bot export / import
	if agent.IsSafeReadOnlyCommandLineWithRoots("posse bot export AuditBot", roots) {
		t.Fatal("posse bot export must not be allowed in read-only shell")
	}
	if agent.IsSafeReadOnlyCommandLineWithRoots("posse bot import /tmp/a.json", roots) {
		t.Fatal("posse bot import must not be allowed in read-only shell")
	}
}
