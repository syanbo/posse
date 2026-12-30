package app

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"

	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// previewDiscussion 打开一个有两位成员的讨论：发言、请求、完整回复、等你回答的问题、失败和中断的轮次、关键消息都有。
func previewDiscussion(a *app) {
	now := time.Now()
	at := func(min int) time.Time { return now.Add(-time.Duration(min) * time.Minute) }
	key := "fp/d_1"
	a.selected = discTabKey(key)
	ago := at(1)
	a.disc.list = []discSummary{
		{Key: key, Title: "重做登录流程", ProjectID: "p5", ProjectName: "Skill", Status: "active", MsgSeq: 9, CreatedAt: at(90), Questions: 1, Active: 1, Members: 2,
			MemberList: []discMemberBrief{
				{ID: "mb1", Name: "Claude 方案", Agent: "claude", BotID: "r_arch", Color: 0},
				{ID: "mb2", Name: "Codex 审查", Agent: "codex", BotID: "r_review", Color: 2},
			},
			Last: &discMessage{Kind: "question", AuthorName: "Codex 审查", Body: "要不要保留旧的短信登录入口？", CreatedAt: ago}},
		{Key: "fp/d_2", Title: "IM 重连路径梳理", ProjectID: "p1", ProjectName: "Apps", Status: "active", MsgSeq: 14, CreatedAt: at(300), Members: 5,
			MemberList: []discMemberBrief{
				{ID: "m2a", Name: "Claude", Agent: "claude"},
				{ID: "m2b", Name: "Antigravity", Agent: "antigravity"},
				{ID: "m2c", Name: "Grok", Agent: "grok"},
				{ID: "m2d", Name: "架构师", BotID: "r_arch", Color: 3},
				{ID: "m2e", Name: "Codex", Agent: "codex"},
			},
			Last: &discMessage{Kind: "reply", AuthorName: "Claude", Body: "四条路径里飞行模式恢复后会重复建连，日志位置见报告。", CreatedAt: at(40)}},
		{Key: "fp/d_3", Title: "安卓 qa 包打包失败", ProjectID: "p6", ProjectName: "Works", Status: "archived", MsgSeq: 6, CreatedAt: at(2000), Members: 1,
			MemberList: []discMemberBrief{
				{ID: "m3a", Name: "Grok", Agent: "grok"},
			},
			Last: &discMessage{Kind: "reply", AuthorName: "Grok", Body: "JDK 版本不对，已经说明。", CreatedAt: at(1900)}},
	}
	a.state.DiscRead = map[string]int64{key: 9, "fp/d_2": 11, "fp/d_3": 6}
	keyAt := at(30)
	msgs := []discMessage{
		{ID: "m1", Seq: 1, Kind: "user", Body: "这周把登录页重做一下：去掉验证码弹窗，记住密码用钥匙串。先各自看看方案。", CreatedAt: at(80), KeyAt: &keyAt},
		{ID: "m2", Seq: 2, Kind: "user", Body: "先读一下 LoginView.swift，列出要改的地方。", Target: "mb1", TargetName: "Claude 方案", Execution: "x1", CreatedAt: at(70)},
		{ID: "m3", Seq: 3, Kind: "reply", AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude", Execution: "x1", Outcome: "done", CreatedAt: at(60),
			Report: "/Users/x/Skill/.posse/discussions/mb1/login-plan.md",
			Body:   "## 要改的地方\n\n1. `LoginView.swift`：删掉 `CaptchaSheet`，表单下面加「记住密码」开关。\n2. `Keychain.swift`：新增 `savePassword(_:for:)`，service 用 `com.example.skill`。\n3. `LoginViewModel`：登录成功后按开关决定是否写钥匙串。\n\n不需要改注册流程。"},
		{ID: "m4", Seq: 4, Kind: "user", Body: "复核一下 Claude 的方案，有风险就指出来，然后按方案实现。", Quote: "m3", Target: "mb2", TargetName: "Codex 审查", Execution: "x2", CreatedAt: at(50),
			Attachments: []discAttachment{{ID: "a1", Name: "登录页设计稿.png", Path: ".posse/discussions/d_1/attachments/a1/登录页设计稿.png", Size: 482113}}},
		{ID: "m5", Seq: 5, Kind: "question", AuthorMember: "mb2", AuthorName: "Codex 审查", AuthorAgent: "codex", Execution: "x2", Question: "q1", Body: "要不要保留旧的短信登录入口？去掉验证码弹窗后它也会跟着失效。", CreatedAt: ago,
			Choices: []string{"保留，另开一个入口", "去掉", "先保留，下个版本再去掉"}},
		{ID: "m6", Seq: 6, Kind: "user", Body: "再试一次打包，把错误贴回来。", Target: "mb1", TargetName: "Claude 方案", Execution: "x3", CreatedAt: at(45)},
		{ID: "m7", Seq: 7, Kind: "reply", AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude", Execution: "x3", Outcome: "failed", CreatedAt: at(44),
			Body: "打包在 `resguardArmQa` 失败：JDK 版本不对（需要 17，本机是 21）。没有改构建配置。"},
		{ID: "m8", Seq: 8, Kind: "user", Body: "顺便把单测补上。", Target: "mb1", TargetName: "Claude 方案", Execution: "x4", CreatedAt: at(3)},
		{ID: "m9", Seq: 9, Kind: "user", Body: "注册页也看一下有没有同样的问题。", Target: "mb1", TargetName: "Claude 方案", Execution: "x5", CreatedAt: at(2)},
	}
	execs := map[string]discExec{
		"x1": {ID: "x1", Member: "mb1", Message: "m2", State: "done", Agent: "claude", WorkspaceID: "w5", WorkspaceLabel: "Skill/main", TaskID: "k9", Worker: "t9", Terminal: true, CreatedAt: at(70)},
		"x2": {ID: "x2", Member: "mb2", Message: "m4", State: "waiting", Agent: "codex", WorkspaceID: "w6", WorkspaceLabel: "Skill/feat-login", TaskID: "k2", Worker: "t5", Terminal: true, CreatedAt: at(50)},
		"x3": {ID: "x3", Member: "mb1", Message: "m6", State: "failed", Agent: "claude", WorkspaceLabel: "Skill/main", CreatedAt: at(45)},
		"x4": {ID: "x4", Member: "mb1", Message: "m8", State: "interrupted", Reason: "worker agent exited before reporting", Agent: "claude", WorkspaceLabel: "Skill/main", CreatedAt: at(3)},
		"x5": {ID: "x5", Member: "mb1", Message: "m9", State: "held", Reason: "concurrent:Codex 审查", Agent: "claude", WorkspaceLabel: "Skill/main", CreatedAt: at(2)},
	}
	a.disc.sel = key
	a.disc.d = &discDetail{key: key, info: a.disc.list[0], msgs: msgs, execs: execs, keyMsgs: []discMessage{msgs[0], msgs[2]}, md: map[string][]mdBlock{}, rev: 30,
		members: []discMember{
			{ID: "mb1", Name: "Claude 方案", Agent: "claude", Model: "opus", WorkspaceLabel: "Skill/main", TaskID: "k9", Worker: "t9", Paused: "worker agent exited before reporting", ConfigVersion: 2, WorkerConfig: 1},
			{ID: "mb2", Name: "Codex 审查", Agent: "codex", Effort: "high", WorkspaceLabel: "Skill/feat-login", TaskID: "k2", Worker: "t5",
				Terminal: &terminalInfo{ID: "t5", WorkspaceID: "w6", Agent: "codex", Running: true, AgentState: state("working")}},
		}}
	a.disc.d.keyMsgs[1].KeyAt = &keyAt
	a.disc.d.msgs[2].KeyAt = &keyAt
	a.disc.d.info.Summary = "- 登录页去掉验证码弹窗，记住密码写钥匙串。\n- 实现由 **Codex 审查** 在 `feat-login` 上做。\n- 还没定：旧的短信登录入口留不留。"
	a.disc.d.info.SummaryBy = "Claude 方案"
	a.disc.targets = []string{"mb1"}
	a.disc.quote = "m7"
	a.disc.panel = true
}

func renderDiscussionPreviews(t *testing.T, dark bool, suffix string) {
	a := previewApp(t)
	previewDiscussion(a)
	savePNG(t, newPreviewTester(a, dark), "discussions-"+suffix+".png")

	// 窄窗口、右边一栏收起；往上翻着时来了新消息
	a = previewApp(t)
	previewDiscussion(a)
	a.disc.panel, a.disc.quote = false, ""
	a.disc.d.seen = 6
	a.state.SidebarHidden = true
	tt := newPreviewTester(a, dark)
	tt.Resize(900, 700)
	a.disc.d.scrollState().ScrollTo(0, 0)
	a.disc.d.follow = false
	a.markDirty()
	tt.Frame()
	a.disc.d.seen = 6
	for range 3 {
		tt.Frame()
	}
	savePNG(t, tt, "discussions-narrow-"+suffix+".png")

	// 回答问题、搜索结果
	a = previewApp(t)
	previewDiscussion(a)
	a.disc.answerQ, a.disc.text = "q1", "保留，但放到“其他登录方式”里。"
	a.disc.searchQ, a.disc.search = "钥匙串", "钥匙串"
	a.disc.hits = []discMessage{a.disc.d.msgs[0], a.disc.d.msgs[2]}
	savePNG(t, newPreviewTester(a, dark), "discussions-answer-search-"+suffix+".png")

	// 带选项的问题：滚到问题那里，选项和「回答…」排一行
	a = previewApp(t)
	previewDiscussion(a)
	a.disc.quote = ""
	a.disc.reveal = "m5"
	tt = newPreviewTester(a, dark)
	for range 3 {
		tt.Frame()
	}
	savePNG(t, tt, "discussions-choices-"+suffix+".png")

	// 多选问题：纵向勾选框 + 可选附言输入 + 提交按钮
	a = previewApp(t)
	previewDiscussion(a)
	a.disc.quote = ""
	a.disc.d.msgs[4].Multi = true
	a.disc.d.msgs[4].Choices = []string{"A 宋保 | 历史同问题处理人", "B 翁杰杰 | 近90天该仓高频提交", "C 杨俊杰 | 同平台同组件负责"}
	a.disc.setMultiDraft("q1", multiAnswerDraft{selected: []bool{true, true, false}, note: "明天中午前先看"})
	a.disc.reveal = "m5"
	tt = newPreviewTester(a, dark)
	for range 3 {
		tt.Frame()
	}
	savePNG(t, tt, "discussions-multi-choices-"+suffix+".png")

	// 成员 @ 成员：消息署成员的名字，带 @ 标签，下面是对方那一轮的状态
	a = previewApp(t)
	previewDiscussion(a)
	a.disc.quote = ""
	a.disc.d.msgs = append(a.disc.d.msgs,
		discMessage{ID: "m10", Seq: 10, Kind: "delegate", AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude", Target: "mb2", TargetName: "Codex 审查", Execution: "x6",
			Body: "方案在 `login-plan.md`，请按它实现，重点看 **钥匙串** 那一步。", CreatedAt: time.Now()},
		discMessage{ID: "m11", Seq: 11, Kind: "reply", AuthorMember: "mb2", AuthorName: "Codex 审查", AuthorAgent: "codex", Execution: "x6", Outcome: "done", Body: "已按方案实现，单测通过。", CreatedAt: time.Now()})
	a.disc.d.execs["x6"] = discExec{ID: "x6", Member: "mb2", Message: "m10", State: "done", Agent: "codex", WorkspaceLabel: "Skill/feat-login", TaskID: "k2", Worker: "t5", Terminal: true}
	a.disc.reveal = "m11"
	tt = newPreviewTester(a, dark)
	for range 3 {
		tt.Frame()
	}
	savePNG(t, tt, "discussions-delegate-"+suffix+".png")

	// 多 @ 并行派发 + 耗时 + 实时进度行 + 展开的过程时间线
	a = previewApp(t)
	previewDiscussion(a)
	a.disc.quote = ""
	a.disc.targets = []string{"mb1", "mb2"}
	now := time.Now()
	s1, e1 := now.Add(-42*time.Second), now.Add(-14*time.Second)
	s2 := now.Add(-18 * time.Second)
	a.disc.d.msgs = append(a.disc.d.msgs, discMessage{
		ID: "m12", Seq: 12, Kind: "user", Target: "mb1", TargetName: "Claude 方案", Execution: "x12a",
		Targets: []discTargetRef{
			{ID: "mb1", Name: "Claude 方案", Execution: "x12a"},
			{ID: "mb2", Name: "Codex 审查", Execution: "x12b"},
		},
		Body: "两位分别从交互和安全性评估一下登录态刷新方案。", CreatedAt: now.Add(-45 * time.Second),
	})
	a.disc.d.execs["x12a"] = discExec{ID: "x12a", Member: "mb1", Message: "m12", State: "done", Agent: "claude", WorkspaceLabel: "Skill/main", TaskID: "k9", Worker: "t9", Terminal: true, StartedAt: &s1, EndedAt: &e1, TraceCount: 4}
	a.disc.d.execs["x12b"] = discExec{ID: "x12b", Member: "mb2", Message: "m12", State: "running", Agent: "codex", WorkspaceLabel: "Skill/feat-login", TaskID: "k2", Worker: "t5", Terminal: true, StartedAt: &s2}
	a.disc.d.progress = map[string]discProgress{
		"x12b": {Tool: "shell", ToolInput: "go test ./internal/store ./internal/daemon", Subagents: 1},
	}
	a.disc.traceOpen = map[string]bool{"x12a": true}
	a.disc.traceAt = map[string]time.Time{"x12a": now}
	a.disc.traceData = map[string]discExecTrace{
		"x12a": {
			ExecID: "x12a", EventCount: 4, Finalized: true,
			Summary: discExecTraceSummary{Tools: 2, Commands: 1, Web: 1, Events: []discExecTraceEvent{
				{Kind: "tool", Name: "Read", Detail: "internal/app/login.go", Count: 2},
				{Kind: "cli", Name: "shell", Detail: "go test ./internal/app -run TestLogin"},
				{Kind: "search", Name: "search", Detail: "macOS Keychain kSecAttrAccessible"},
			}},
		},
	}
	a.disc.reveal = "m12"
	tt = newPreviewTester(a, dark)
	for range 3 {
		tt.Frame()
	}
	savePNG(t, tt, "discussions-multi-progress-"+suffix+".png")

	// 长消息
	a = previewApp(t)
	previewDiscussion(a)
	long := a.disc.d.msgs[2]
	long.ID, long.Seq, long.Body = "m10", 10, strings.Repeat("这是一段很长的回复，用来看换行和滚动。", 30)+"\n\n```go\nfunc savePassword(p string, account string) error {\n\treturn keychain.Set(\"com.example.skill\", account, p)\n}\n```"
	a.disc.d.msgs = append(a.disc.d.msgs, long)
	savePNG(t, newPreviewTester(a, dark), "discussions-long-"+suffix+".png")

	// 图片附件直接显示：一张横的设计稿、一张竖的长截图，再带一个普通文件
	a = previewApp(t)
	previewDiscussion(a)
	previewDiscImages(t, a)
	a.disc.panel, a.state.SidebarHidden = false, true
	a.disc.stickBottom()
	tt = newPreviewTester(a, dark)
	for range 3 {
		tt.Frame()
	}
	savePNG(t, tt, "discussions-images-"+suffix+".png")

	// 点开的大图
	for path := range a.discThumbs.m {
		if filepath.Base(path) == "design.png" {
			pi, err := decodeDiscFull(path)
			if err != nil {
				t.Fatal(err)
			}
			a.discView = discViewer{open: true, path: path, bm: ui.NewBitmap(pi.Img), size: pi.Size}
		}
	}
	tt = newPreviewTester(a, dark)
	for range 3 {
		tt.Frame()
	}
	savePNG(t, tt, "discussions-image-viewer-"+suffix+".png")
	a.discView = discViewer{}

	// 归档的讨论
	a = previewApp(t)
	previewDiscussion(a)
	a.disc.d.info.Status = "archived"
	a.disc.list[0].Status = "archived"
	savePNG(t, newPreviewTester(a, dark), "discussions-archived-"+suffix+".png")
}

// previewDiscImages 在临时目录里放两张图片当附件，缩略图预先解好（预览不等后台解码）。
func previewDiscImages(t *testing.T, a *app) {
	dir := t.TempDir()
	d := a.disc.d
	d.info.ProjectID, d.info.ProjectPath = "", dir
	write := func(name string, w, h int, top, bottom color.RGBA) discAttachment {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := range h {
			k := float64(y) / float64(h)
			c := color.RGBA{uint8(float64(top.R)*(1-k) + float64(bottom.R)*k), uint8(float64(top.G)*(1-k) + float64(bottom.G)*k), uint8(float64(top.B)*(1-k) + float64(bottom.B)*k), 255}
			for x := range w {
				img.SetRGBA(x, y, c)
			}
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		img, err := decodeDiscThumb(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if a.discThumbs.m == nil {
			a.discThumbs.m = map[string]*discThumb{}
		}
		th := &discThumb{}
		th.set(img)
		a.discThumbs.m[filepath.Join(dir, name)] = th
		return discAttachment{ID: name, Name: name, Path: name, Size: int64(buf.Len())}
	}
	atts := []discAttachment{
		write("design.png", 1600, 1000, color.RGBA{243, 242, 239, 255}, color.RGBA{217, 119, 87, 255}),
		write("screenshot.png", 590, 1280, color.RGBA{40, 44, 52, 255}, color.RGBA{91, 141, 239, 255}),
		// 和消息底色一样的白底截图：靠描边看出边界
		write("white.png", 900, 240, color.RGBA{255, 255, 255, 255}, color.RGBA{255, 255, 255, 255}),
		{ID: "notes", Name: "notes.md", Path: "notes.md", Size: 2048},
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("# notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.msgs = append(d.msgs, discMessage{ID: "m10", Seq: 10, Kind: "user", Body: "图片不直接显示", Attachments: atts, CreatedAt: time.Now()})
	a.disc.quote = ""
}

// previewAvatar 给预览放一张头像（竖条渐变，看得出裁剪和圆角），直接进缓存，不经磁盘。
func previewAvatar(a *app) string {
	img := image.NewRGBA(image.Rect(0, 0, 96, 96))
	for y := range 96 {
		for x := range 96 {
			img.Set(x, y, color.RGBA{uint8(200 - x), uint8(120 + y), 180, 255})
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	bm, err := ui.DecodeBitmap(buf.Bytes())
	if err != nil {
		panic(err)
	}
	sha := strings.Repeat("e5", 32)
	if a.avatars == nil {
		a.avatars = map[string]avatarEntry{}
	}
	a.avatars[sha] = avatarEntry{img: bm, checked: time.Now()}
	return sha
}

func TestPreviewDiscLarkMentions(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	now := time.Now()
	at := func(sec int) time.Time { return now.Add(-time.Duration(sec) * time.Second) }
	for _, dark := range []bool{true, false} {
		suffix := map[bool]string{true: "dark", false: "light"}[dark]
		a := previewApp(t)
		a.profile.loaded = true
		a.profile.info.ID = "host_self"
		a.profile.info.Name = "邓博"
		a.disc.self = "host_self"
		key := "fp/coffee_grp"
		info := discSummary{
			Key: key, Title: "☕ 咖啡", ProjectID: "p6", ProjectName: "Works", Status: "active",
			Lark: true, LarkChatType: "group", LarkChatName: "☕ 咖啡", Members: 1, CreatedAt: at(300),
		}
		s1, e1 := at(180), at(169)
		s2, e2 := at(120), at(111)
		s3, e3 := at(60), at(43)
		msgs := []discMessage{
			{
				ID: "m1", Seq: 1, Kind: "user", AuthorID: "lark:ou_lv", AuthorName: "吕笑海",
				Target: "mb1", TargetName: "☕ 咖啡", Execution: "x1", CreatedAt: at(180),
				Body: "[Feishu chat_id=oc_1 chat_type=group message_id=om_1 sender=吕笑海]\n\n领导 还不喜欢吗 @谢建",
			},
			{ID: "r1", Seq: 2, Kind: "reply", AuthorMember: "mb1", AuthorName: "☕ 咖啡", AuthorAgent: "antigravity", Execution: "x1", Outcome: "done", Body: "NO_REPLY", CreatedAt: at(169)},
			{
				ID: "m2", Seq: 3, Kind: "user", AuthorID: "lark:ou_xie", AuthorName: "谢建",
				Target: "mb1", TargetName: "☕ 咖啡", Execution: "x2", CreatedAt: at(120),
				Body: "[Feishu chat_id=oc_1 chat_type=group message_id=om_2 sender=谢建]\n\n[Quoted message om_0 · 邓博 · 2026-12-30 13:12]\nOneGo\n\n@邓博 像某种导航的\n定位的",
			},
			{ID: "r2", Seq: 4, Kind: "reply", AuthorMember: "mb1", AuthorName: "☕ 咖啡", AuthorAgent: "antigravity", Execution: "x2", Outcome: "done", Body: "@谢建 带 Go 看着像出行导航，@所有人 也可以看下其他备选", CreatedAt: at(103)},
			{
				ID: "m3", Seq: 5, Kind: "user", AuthorID: "host_self", AuthorName: "邓博",
				Target: "mb1", TargetName: "☕ 咖啡", Execution: "x3", CreatedAt: at(60),
				Body: "测试邮箱 test@acme.com 和包名 @google/genai 不高亮，但 @吕笑海 和 @谢建 要高亮",
			},
			{ID: "r3", Seq: 6, Kind: "reply", AuthorMember: "mb1", AuthorName: "☕ 咖啡", AuthorAgent: "antigravity", Execution: "x3", Outcome: "done", Body: "好的 @邓博，@Override 和 `@邓博` 都不误标。", CreatedAt: at(43)},
		}
		execs := map[string]discExec{
			"x1": {ID: "x1", Member: "mb1", Message: "m1", State: "done", Agent: "antigravity", Reply: "r1", StartedAt: &s1, EndedAt: &e1},
			"x2": {ID: "x2", Member: "mb1", Message: "m2", State: "done", Agent: "antigravity", Reply: "r2", StartedAt: &s2, EndedAt: &e2, TraceCount: 2},
			"x3": {ID: "x3", Member: "mb1", Message: "m3", State: "done", Agent: "antigravity", Reply: "r3", StartedAt: &s3, EndedAt: &e3},
		}
		a.selected = discTabKey(key)
		a.disc.list = []discSummary{info}
		a.disc.sel = key
		a.disc.panel = false
		a.state.SidebarHidden = true
		a.disc.chatterExpanded = map[string]bool{"silent-m1": true}
		a.disc.d = &discDetail{
			key: key, info: info,
			members: []discMember{{ID: "mb1", Discussion: key, Name: "☕ 咖啡", Agent: "antigravity"}},
			msgs:    msgs, execs: execs, md: map[string][]mdBlock{}, follow: true,
		}
		a.disc.details = map[string]*discDetail{key: a.disc.d}
		tt := newPreviewTester(a, dark)
		tt.Resize(1200, 820)
		for range 3 {
			tt.Frame()
		}
		savePNG(t, tt, "disc-lark-mentions-"+suffix+".png")
	}
}
