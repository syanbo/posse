package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/client"
	"posse/internal/rpc"
)

// fakeDaemon 记下窗口发来的讨论操作；别的方法没有处理函数，轮询报错不影响这里看的东西。
type fakeDaemon struct {
	mu    sync.Mutex
	calls []fakeCall
}

type fakeCall struct {
	method string
	params map[string]any
}

func (f *fakeDaemon) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeDaemon) find(method string) (map[string]any, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c.method == method {
			return c.params, true
		}
	}
	return nil, false
}

func startFakeDaemon(t *testing.T, extra ...map[string]rpc.Handler) (*fakeDaemon, *client.Client) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "pd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeDaemon{}
	srv := rpc.NewServer()
	for _, m := range []string{"discussion.post", "discussion.answer", "discussion.confirm", "discussion.retry", "discussion.cancel", "discussion.key",
		"discussion.member.restart", "discussion.archive", "discussion.isolate"} {
		srv.Handle(m, func(ctx context.Context, raw json.RawMessage) (any, error) {
			var p map[string]any
			json.Unmarshal(raw, &p)
			f.mu.Lock()
			f.calls = append(f.calls, fakeCall{m, p})
			f.mu.Unlock()
			return map[string]any{"message": map[string]any{"seq": 10}}, nil
		})
	}
	for _, hs := range extra {
		for m, h := range hs {
			srv.Handle(m, func(ctx context.Context, raw json.RawMessage) (any, error) {
				var p map[string]any
				json.Unmarshal(raw, &p)
				f.mu.Lock()
				f.calls = append(f.calls, fakeCall{m, p})
				f.mu.Unlock()
				return h(ctx, raw)
			})
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go srv.Serve(ctx, ln)
	return f, &client.Client{Home: dir, Socket: sock}
}

// waitCall 一边出帧（跑完后台协程交回主线程的更新）一边等窗口发出这个调用。
func waitCall(t *testing.T, tt *ui.Tester, f *fakeDaemon, method string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if p, ok := f.find(method); ok {
			return p
		}
		tt.Frame()
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("window did not call %s; calls: %+v", method, f.calls)
	return nil
}

func discTester(t *testing.T, extra ...map[string]rpc.Handler) (*app, *ui.Tester, *fakeDaemon) {
	t.Helper()
	f, c := startFakeDaemon(t, extra...)
	a := previewApp(t)
	previewDiscussion(a)
	a.c = c
	a.disc.targets, a.disc.quote, a.disc.panel = nil, "", false
	// 成员现在的名字和历史消息里的 @ 快照不同，菜单项和消息上的标签分得开
	a.disc.d.members[1].Name = "Codex 复核"
	// 暂停的成员还有一条排队的请求：输入框上面给「重新启动并继续」
	x := a.disc.d.execs["x4"]
	x.ID, x.State, x.Reason, x.CreatedAt = "x6", "queued", "", time.Now()
	a.disc.d.execs["x6"] = x
	// 窗口够高，所有消息都在可见区里，点得到
	tt := newTester(a.build, 1400, 3200)
	for range 3 {
		tt.Frame()
	}
	return a, tt, f
}

func TestDiscussionTitleBar(t *testing.T) {
	a := previewApp(t)
	previewDiscussion(a)
	a.disc.panel = false
	tt := newPreviewTesterSize(a, true, 1512, 864)
	countSize, ok := tt.Find("2 个成员")
	if !ok || countSize.W <= 0 {
		t.Fatal("discussion member count missing")
	}
	title := "[Feishu] 登录流程排查 · https://example.com/record/" + strings.Repeat("0123456789abcdef", 8)
	a.disc.list[0].Title, a.disc.d.info.Title = title, title
	a.disc.list[0].Lark = true
	a.markDirty()
	tt.Frame()
	checkBar := func(width int) {
		t.Helper()
		var titles int
		for _, text := range tt.Texts() {
			if text == title {
				titles++
			}
		}
		// 侧栏单行群聊行（行标签与唯一文字同名会被 Tester.labelShown 去重）占 1 份，右侧主区单顶栏只应出现 1 份标题。
		if titles != 2 {
			t.Fatalf("found %d copies of the selected title in the window, want 2", titles)
		}
		detailButton := center(t, tt, "显示详情")
		if count, ok := tt.Find("2 个成员"); !ok || count.W < countSize.W || count.Y+count.H > 2*detailButton.Y {
			t.Fatalf("member count clipped or outside title bar: %+v, needs width %g", count, countSize.W)
		}
		var right float32
		for _, label := range []string{"更多", "显示详情"} {
			r, ok := tt.Find(label)
			if !ok || r.W <= 0 || r.H <= 0 || r.X < right || r.X+r.W > float32(width) || detailButton.Y < r.Y || detailButton.Y >= r.Y+r.H {
				t.Fatalf("title bar action %q at %+v, previous right %g, detail at %+v", label, r, right, detailButton)
			}
			right = r.X + r.W
		}
	}
	checkBar(1512)
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "discussion-title-bar-dark.png")
	}
	a.state.SidebarWidth = sidebarMax()
	a.markDirty()
	tt.Resize(minWindowWidth, minWindowHeight)
	tt.Frame()
	checkBar(minWindowWidth)
	if _, ok := tt.Find("搜索"); ok {
		t.Fatal("search is still in the title bar")
	}
	click(t, tt, "显示详情")
	tt.Advance(250 * time.Millisecond)
	if _, ok := tt.Find("成员"); !ok || !tt.HasText("搜索这个讨论") {
		t.Fatal("compact details panel did not open with search and members")
	}
	click(t, tt, "隐藏详情")
	if a.disc.panel {
		t.Fatal("compact details panel did not close from the title bar")
	}
	click(t, tt, "更多")
	if !tt.HasText("编辑讨论…") {
		t.Fatal("discussion menu did not open")
	}
	tt.Key(0, ui.KeyEscape)
	a.closeBoard()
	if isDiscKey(a.selected) {
		t.Fatal("discussion page did not close")
	}
}

func TestDiscussionPanelRemountLayout(t *testing.T) {
	for _, width := range []int{460, 1120} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			a := previewApp(t)
			previewDiscussion(a)
			d := a.disc.d
			d.msgs = d.msgs[:1]
			mounted := ui.NewSignal(false)
			tt := newTester(func() {
				ui.Show(mounted, func() {
					a.reactive(func() {
						a.groupChatPage(d.key)
					})
				})
			}, width, 700)
			tt.SetPreferences(ui.Preferences{ReduceMotion: true})
			mounted.Set(true)
			tt.Frame()
			tt.Advance(40 * time.Millisecond)
			if !tt.HasText("搜索这个讨论") {
				t.Fatal("open details missing after mount")
			}
			title, okTitle := tt.Find(d.info.Title)
			count, okCount := tt.Find("2 个成员")
			if !okTitle || !okCount {
				t.Fatal("header missing title or member count")
			}
			if width == 460 {
				if count.Y < title.Y+title.H-1 || !tt.HasText("隐藏详情") || d.seen != 0 {
					t.Fatalf("compact header or overlay: title=%+v count=%+v seen=%d", title, count, d.seen)
				}
			} else if d.seen != d.msgs[0].Seq {
				t.Fatalf("open side panel hid a visible message: seen=%d", d.seen)
			}
		})
	}
}

func TestDiscussionHeaderAfterDetailLoads(t *testing.T) {
	a := previewApp(t)
	previewDiscussion(a)
	d := a.disc.d
	loaded := ui.NewSignal(false)
	tt := newTester(func() {
		a.band(func() {
			ui.Show(loaded, func() {
				a.discHeaderInfo(d)
			})
		})
	}, 320, 100)
	loaded.Set(true)
	tt.Frame()
	tt.Advance(40 * time.Millisecond)
	title, okTitle := tt.Find(d.info.Title)
	count, okCount := tt.Find("2 个成员")
	if !okTitle || !okCount || count.Y < title.Y+title.H-1 {
		t.Fatalf("loaded header did not wrap: title=%+v count=%+v", title, count)
	}
}

func TestDiscussionPanelSlide(t *testing.T) {
	for _, width := range []int{1400, minWindowWidth} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			a := previewApp(t)
			previewDiscussion(a)
			a.disc.panel = false
			tt := newTester(a.build, width, 700)
			tt.Frame()
			fieldX := func() float32 {
				t.Helper()
				r, ok := tt.Find("搜索这个讨论")
				if !ok || r.W <= 0 || r.X >= float32(width) {
					t.Fatalf("search field outside visible panel: %+v", r)
				}
				return r.X
			}
			click(t, tt, "显示详情")
			tt.Advance(70 * time.Millisecond)
			opening := fieldX()
			tt.Advance(450 * time.Millisecond)
			open := fieldX()
			if opening <= open {
				t.Fatalf("panel did not slide in from the right: mid %v, end %v", opening, open)
			}
			if (open < float32(width)/2) != (width == minWindowWidth) {
				t.Fatalf("panel opened at %v in a %d-wide window", open, width)
			}
			click(t, tt, "隐藏详情")
			tt.Advance(90 * time.Millisecond)
			closing := fieldX()
			click(t, tt, "显示详情")
			tt.Advance(140 * time.Millisecond)
			reopened := fieldX()
			if !(open < reopened && reopened < closing) {
				t.Fatalf("panel did not reverse in motion: open %v, closing %v, reopening %v", open, closing, reopened)
			}
			tt.Advance(450 * time.Millisecond)
			click(t, tt, "隐藏详情")
			tt.Advance(500 * time.Millisecond)
			if tt.HasText("搜索这个讨论") {
				t.Fatal("closed panel still exposes its search field")
			}
			tt.SetPreferences(ui.Preferences{ReduceMotion: true})
			click(t, tt, "显示详情")
			if x := fieldX(); x != open {
				t.Fatalf("reduced motion opened at %v, want %v", x, open)
			}
			click(t, tt, "隐藏详情")
			if tt.HasText("搜索这个讨论") {
				t.Fatal("reduced motion left the closing panel visible")
			}
		})
	}
}

func TestDiscussionPanelResize(t *testing.T) {
	const wide = 1600
	windowWidth := wide
	a := previewApp(t)
	previewDiscussion(a)
	a.home = t.TempDir()
	tt := newPreviewTesterSize(a, true, wide, 760)
	thread := a.disc.view
	if width := wide - thread.X - thread.W; width != 260 {
		t.Fatalf("initial details width = %v", width)
	}
	fieldX := func() float32 {
		t.Helper()
		r, ok := tt.Find("搜索这个讨论")
		if !ok {
			t.Fatal("details search field missing")
		}
		return r.X
	}
	fieldInset := fieldX() - (thread.X + thread.W)
	drag := func(offset, delta, wantWidth float32) {
		t.Helper()
		x := fieldX() - fieldInset + offset
		tt.MoveTo(ui.Point{X: x, Y: 320})
		tt.Frame()
		if tt.Cursor() != style.CursorResizeEW {
			t.Fatalf("missing resize cursor at %v", x)
		}
		saves := uiSaveSeq.Load()
		tt.Press(ui.Point{X: x, Y: 320}, 0)
		tt.Frame()
		tt.MoveTo(ui.Point{X: x + delta, Y: 320})
		tt.Frame()
		tt.Frame()
		if width := float32(windowWidth) - fieldX() + fieldInset; width != wantWidth {
			t.Fatalf("details width during drag = %v, want %v", width, wantWidth)
		}
		if uiSaveSeq.Load() != saves {
			t.Fatal("details width saved before release")
		}
		tt.Release(ui.Point{X: x + delta, Y: 320})
		tt.Frame()
		waitState(t, a.home, func(s uiState) bool { return s.DiscPanelWidth == wantWidth })
	}
	drag(-2, 90, filesPanelMin)
	drag(2, -500, filesPanelMax)

	resize := func(width int) {
		windowWidth = width
		tt.Resize(float32(width), 760)
		settle(tt)
	}
	resize(1200)
	if width := a.disc.view.W; width != discMinMessages() {
		t.Fatalf("message width beside constrained panel = %v, want %v", width, discMinMessages())
	}
	resize(minWindowWidth)
	if x := fieldX(); x >= minWindowWidth/2 {
		t.Fatalf("compact details did not cover the thread: field at %v", x)
	}
	resize(wide)
	if width := wide - fieldX() + fieldInset; width != filesPanelMax {
		t.Fatalf("widening the window restored details width %v, want %v", width, filesPanelMax)
	}
	// 窗口暂时把详情栏压窄时，再拖动要从眼前的分隔线位置起算。
	resize(1200)
	current := float32(windowWidth) - fieldX() + fieldInset
	drag(2, 50, current-50)
}

// 选接收者、打字、⌘↩ 发送：发出的请求带着成员 ID 和客户端请求 ID；发送失败重试沿用同一个 ID。
func TestDiscussionComposerSendsToMember(t *testing.T) {
	a, tt, f := discTester(t)
	if err := tt.Click("所有人"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("@Codex 复核"); err != nil {
		t.Fatalf("recipient menu: %v; texts %v", err, tt.Texts())
	}
	tt.Frame()
	if !slices.Equal(a.disc.targets, []string{"mb2"}) {
		t.Fatalf("targets %v", a.disc.targets)
	}
	if err := tt.Click("给 Codex 复核 的请求（↩ 发送，⇧↩ 换行）"); err != nil {
		t.Fatal(err)
	}
	tt.Type("请复核方案")
	tt.Key(ui.Cmd, ui.KeyEnter)
	p := waitCall(t, tt, f, "discussion.post")
	if p["target"] != "mb2" || p["body"] != "请复核方案" || p["discussion"] != "fp/d_1" || p["clientId"] == "" {
		t.Fatalf("post params %+v", p)
	}
	for range 5 {
		a.runPending()
		tt.Frame()
	}
	if a.disc.text != "" || a.disc.clientID != "" {
		t.Fatalf("draft not cleared after send: %q %q", a.disc.text, a.disc.clientID)
	}
}

// 纯 Enter 直接发送、Shift+Enter 换行，空内容按 Enter 不插入空行也不误发。
func TestDiscussionComposerEnterSendsAndShiftEnterNewlines(t *testing.T) {
	a, tt, f := discTester(t)
	if err := tt.Click("消息（↩ 发送，⇧↩ 换行）"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	// 1. 空内容按 Enter：拦截不插入换行，也不触发发送
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if a.disc.text != "" {
		t.Fatalf("empty enter inserted text: %q", a.disc.text)
	}
	if _, ok := f.find("discussion.post"); ok {
		t.Fatal("empty enter should not post message")
	}

	// 2. Shift+Enter 正常换行，不发送
	tt.Type("第一行")
	tt.Key(ui.Shift, ui.KeyEnter)
	tt.Type("第二行")
	tt.Frame()
	if a.disc.text != "第一行\n第二行" {
		t.Fatalf("Shift+Enter did not insert newline: %q", a.disc.text)
	}
	if _, ok := f.find("discussion.post"); ok {
		t.Fatal("Shift+Enter should not post message")
	}

	// 3. 纯 Enter 直接发送包含换行的正文
	tt.Key(0, ui.KeyEnter)
	p := waitCall(t, tt, f, "discussion.post")
	if p["body"] != "第一行\n第二行" {
		t.Fatalf("enter send body = %q, want %q", p["body"], "第一行\n第二行")
	}
	for range 5 {
		a.runPending()
		tt.Frame()
	}
	if a.disc.text != "" {
		t.Fatalf("draft not cleared after enter send: %q", a.disc.text)
	}
}

// 「回答…」切到回答模式，发出的是 discussion.answer，绑定问题；普通发言不会被当作答案。
func TestDiscussionAnswerFromMessage(t *testing.T) {
	a, tt, f := discTester(t)
	if err := tt.Click("回答…"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.disc.answerQ != "q1" || !tt.HasText("回答 Codex 审查 的问题") {
		t.Fatalf("answer mode: %q", a.disc.answerQ)
	}
	if err := tt.Click("你的回答"); err != nil {
		t.Fatal(err)
	}
	tt.Type("保留")
	tt.Key(ui.Cmd, ui.KeyEnter)
	p := waitCall(t, tt, f, "discussion.answer")
	if p["question"] != "q1" || p["body"] != "保留" {
		t.Fatalf("answer params %+v", p)
	}
	if _, ok := f.find("discussion.post"); ok {
		t.Fatal("answer went out as a plain message")
	}
}

// 执行卡上的按钮：同目录待确认的「仍然继续」、失败一轮的「重试」、暂停队列的「重新启动并继续」。
func TestDiscussionExecCardButtons(t *testing.T) {
	_, tt, f := discTester(t)
	if err := tt.Click("仍然继续"); err != nil {
		t.Fatalf("%v; texts %v", err, tt.Texts())
	}
	if p := waitCall(t, tt, f, "discussion.confirm"); p["execution"] != "x5" {
		t.Fatalf("confirm %+v", p)
	}
	if err := tt.Click("重试"); err != nil {
		t.Fatal(err)
	}
	if p := waitCall(t, tt, f, "discussion.retry"); p["execution"] != "x3" && p["execution"] != "x4" {
		t.Fatalf("retry %+v", p)
	}
	if err := tt.Click("重新启动并继续"); err != nil {
		t.Fatal(err)
	}
	if p := waitCall(t, tt, f, "discussion.member.restart"); p["member"] != "mb1" {
		t.Fatalf("restart %+v", p)
	}
}

// 右键引用一条消息，再发送：请求带着引用；有进行中的请求时归档先列出要处理的请求，不发归档。
func TestDiscussionQuoteAndArchiveBlocked(t *testing.T) {
	a, tt, f := discTester(t)
	// 不弹悬停浮条，右键消息后在上下文菜单里点引用。
	if tt.HasText("引用") {
		t.Fatal("quote button should not exist before opening context menu")
	}
	if err := tt.RightClick("先读一下 LoginView.swift，列出要改的地方。"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("引用"); err != nil {
		t.Fatalf("%v; texts %v", err, tt.Texts())
	}
	tt.Frame()
	if a.disc.quote != "m2" {
		t.Fatalf("quote %q", a.disc.quote)
	}
	if err := tt.Click("消息（↩ 发送，⇧↩ 换行）"); err != nil {
		t.Fatal(err)
	}
	tt.Type("同意")
	tt.Key(ui.Cmd, ui.KeyEnter)
	if p := waitCall(t, tt, f, "discussion.post"); p["quote"] != "m2" || p["target"] != "" {
		t.Fatalf("post %+v", p)
	}
	if err := tt.Click("更多"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("归档"); err != nil {
		t.Fatalf("%v; texts %v", err, tt.Texts())
	}
	tt.Frame()
	if !tt.HasText("还不能归档") {
		t.Fatalf("archive not blocked; texts %v", tt.Texts())
	}
	if _, ok := f.find("discussion.archive"); ok {
		t.Fatal("archive sent with active requests")
	}
}

// msgPages 是假常驻进程的 discussion.show：总共 n 条旧消息（序号 1..n），按 before/after/around 给一页。
func msgPages(n int) rpc.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct{ Before, After, Around, Limit int64 }
		json.Unmarshal(raw, &p)
		var lo, hi int64
		switch {
		case p.Before > 0:
			lo, hi = max(1, p.Before-p.Limit), p.Before-1
		case p.After > 0:
			lo, hi = p.After+1, p.After+p.Limit
		case p.Around > 0:
			lo = max(1, p.Around-p.Limit/2)
			hi = lo + p.Limit - 1
		}
		hi = min(hi, int64(n))
		var msgs []discMessage
		for seq := lo; seq <= hi; seq++ {
			msgs = append(msgs, discMessage{ID: fmt.Sprintf("old%d", seq), Seq: seq, Kind: "reply", AuthorName: "Claude 方案", AuthorAgent: "claude",
				Body: fmt.Sprintf("旧消息 %d\n\n- 第一点\n- 第二点", seq), CreatedAt: time.Now().Add(-48 * time.Hour)})
		}
		v := discView{Messages: msgs}
		if len(msgs) > 0 {
			v.More = msgs[0].Seq > 1
			v.MoreAfter = msgs[len(msgs)-1].Seq < int64(n)
		}
		return v, nil
	}
}

// shiftSeqs 让读进来的几页从序号 101 开始，前面还有 100 条没读进来。
func shiftSeqs(a *app) {
	for i := range a.disc.d.msgs {
		a.disc.d.msgs[i].Seq += 100
	}
	a.disc.d.more = true
}

// 搜索命中还没读进来的旧消息：先往前取到它，再定位、高亮。
func TestDiscussionSearchJumpsToOlder(t *testing.T) {
	for _, width := range []int{1400, minWindowWidth} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			hit := discMessage{ID: "old20", Seq: 20, Kind: "user", Body: "旧消息 20", CreatedAt: time.Now().Add(-48 * time.Hour)}
			a, tt, f := discTester(t, map[string]rpc.Handler{
				"discussion.search": func(_ context.Context, raw json.RawMessage) (any, error) {
					var req struct{ Query string }
					if err := json.Unmarshal(raw, &req); err != nil {
						return nil, err
					}
					if req.Query == "旧消息" {
						return []discMessage{hit}, nil
					}
					return []discMessage{}, nil
				},
				"discussion.show": msgPages(100),
			})
			shiftSeqs(a)
			a.markDirty()
			tt.Resize(float32(width), 760)
			click(t, tt, "显示详情")
			tt.Advance(250 * time.Millisecond)
			pumpUntil := func(what string, cond func() bool) {
				t.Helper()
				until(t, tt, what, func() bool {
					a.runPending()
					return cond()
				})
			}
			click(t, tt, "搜索这个讨论")
			tt.Type("没有这个词")
			click(t, tt, "搜索")
			pumpUntil("empty results", func() bool { return tt.HasText("没有结果") })
			click(t, tt, "清空")
			if _, ok := tt.Find("成员"); !ok || tt.HasText("没有结果") {
				t.Fatal("clearing search did not restore the details panel")
			}
			click(t, tt, "搜索这个讨论")
			tt.Type("旧消息")
			tt.Key(0, ui.KeyEnter)
			pumpUntil("search result", func() bool { return tt.HasText(hit.Body) })
			click(t, tt, hit.Body)
			p := waitCall(t, tt, f, "discussion.show")
			if p["around"] != float64(20) {
				t.Fatalf("jump request %+v", p)
			}
			tt.Advance(250 * time.Millisecond)
			pumpUntil("jumped message", func() bool { return a.disc.revealed == hit.ID })
			if a.disc.d.msg(hit.ID) == nil || a.disc.flash != hit.ID || !tt.HasText(hit.Body) {
				t.Fatalf("jumped message missing, flash %q", a.disc.flash)
			}
			if a.disc.panel != (width == 1400) {
				t.Fatalf("panel open after following result: %t", a.disc.panel)
			}
		})
	}
}

// 「加载更早的消息」：取前一页插到前面，停在原来最上面那条（不跳到底）。
func TestDiscussionLoadOlderKeepsPlace(t *testing.T) {
	a, tt, f := discTester(t, map[string]rpc.Handler{"discussion.show": msgPages(100)})
	shiftSeqs(a)
	a.markDirty()
	tt.Frame()
	first := a.disc.d.msgs[0].ID
	if err := tt.Click("加载更早的消息"); err != nil {
		t.Fatal(err)
	}
	p := waitCall(t, tt, f, "discussion.show")
	if p["before"] != float64(101) || p["limit"] != float64(discPage) {
		t.Fatalf("page request %+v", p)
	}
	deadline := time.Now().Add(3 * time.Second)
	for a.disc.d.msgs[0].ID == first && time.Now().Before(deadline) {
		a.runPending()
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	if n := len(a.disc.d.msgs); n != 9+discPage {
		t.Fatalf("%d messages after one page", n)
	}
	tt.Frame()
	// 测试窗口放得下全部消息，follow 会照实变回 true；这里只看原来最上面那条被滚回视野、不高亮
	if a.disc.revealed != first || a.disc.flash != "" {
		t.Fatalf("reading place: revealed %q flash %q", a.disc.revealed, a.disc.flash)
	}
	if !a.disc.d.more {
		t.Fatal("more pages lost")
	}
}

// 已归档讨论清理附件：先列出文件和大小，取消不动文件；确认后移到废纸篓（只用这里建的临时文件），消息里的附件信息还在。
func TestDiscussionCleanAttachments(t *testing.T) {
	// 照常驻进程的布局：attachments/<附件 ID>/<文件名>
	dir := filepath.Join(t.TempDir(), "attachments")
	var files []string
	for i, body := range []string{"一", "二二"} {
		p := filepath.Join(dir, fmt.Sprint("a", i), fmt.Sprintf("posse-disc-clean-%d-%d.txt", time.Now().UnixNano(), i))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
		files = append(files, p)
	}
	a, tt, f := discTester(t, map[string]rpc.Handler{
		"discussion.attachments": func(context.Context, json.RawMessage) (any, error) {
			var items []map[string]any
			for i, p := range files {
				_, err := os.Stat(p)
				items = append(items, map[string]any{"id": fmt.Sprint("a", i), "name": filepath.Base(p), "size": 3, "abs": p, "exists": err == nil})
			}
			return map[string]any{"dir": dir, "items": items}, nil
		},
	})
	a.disc.d.info.Status = "archived"
	a.disc.list[0].Status = "archived"
	a.markDirty()
	// 测试里没有主线程的消息循环，换掉移废纸篓的函数：平时挪进临时目录，
	// POSSE_TRASH_TEST=1 时用系统的 trash 命令真的移到废纸篓（只有这里建的临时文件）
	bin := t.TempDir()
	a.trashItem = func(p string) error { return os.Rename(p, filepath.Join(bin, filepath.Base(p))) }
	if os.Getenv("POSSE_TRASH_TEST") == "1" {
		a.trashItem = func(p string) error { return exec.Command("/usr/bin/trash", p).Run() }
	}
	open := func() {
		t.Helper()
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		tt.Frame()
		if err := tt.Click("更多"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if err := tt.Click("清理附件…"); err != nil {
			t.Fatalf("%v; texts %v", err, tt.Texts())
		}
		waitCall(t, tt, f, "discussion.attachments")
		deadline := time.Now().Add(3 * time.Second)
		for !a.confirming && time.Now().Before(deadline) {
			a.runPending()
			tt.Frame()
			time.Sleep(10 * time.Millisecond)
		}
		tt.Frame()
		if !tt.HasText("把 2 个附件（6 B）移到废纸篓？") {
			t.Fatalf("confirm not shown; texts %v", tt.Texts())
		}
	}
	open()
	if err := tt.Click("取消"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	for _, p := range files {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("cancel removed %s", p)
		}
	}
	open()
	if err := tt.Click("移到废纸篓"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		tt.Frame()
		gone := 0
		for _, p := range files {
			if _, err := os.Stat(p); err != nil {
				gone++
			}
		}
		if gone == len(files) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, p := range files {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("%s still there: %s", p, a.err)
		}
	}
	// 附件目录整个移走，attachments/ 空了也移走，不留空目录
	if _, err := os.Stat(dir); err == nil {
		t.Fatalf("attachments dir left behind: %s", a.err)
	}
	if len(a.disc.d.msgs[3].Attachments) != 1 {
		t.Fatal("attachment info dropped from the message")
	}
}

// 远处的搜索结果（1200 条里的第 5 条）：直接取以它为中心的一页，读进来的不超过窗口；给「跳到最新」。
func TestDiscussionJumpFar(t *testing.T) {
	a, tt, f := discTester(t, map[string]rpc.Handler{"discussion.show": msgPages(1200)})
	for i := range a.disc.d.msgs {
		a.disc.d.msgs[i].Seq += 1200
	}
	a.disc.d.more = true
	a.markDirty()
	tt.Frame()
	a.discJump(a.disc.d, "old5", 5)
	if p := waitCall(t, tt, f, "discussion.show"); p["around"] != float64(5) {
		t.Fatalf("request %+v", p)
	}
	deadline := time.Now().Add(3 * time.Second)
	for a.disc.d.msg("old5") == nil && time.Now().Before(deadline) {
		a.runPending()
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	tt.Frame()
	d := a.disc.d
	if d.msg("old5") == nil || a.disc.revealed != "old5" || !d.moreAfter || len(d.msgs) > discWindow {
		t.Fatalf("far jump: loaded %v revealed %q moreAfter %v len %d", d.msg("old5") != nil, a.disc.revealed, d.moreAfter, len(d.msgs))
	}
	if !tt.HasText("跳到最新") {
		t.Fatal("no way back to the latest messages")
	}
	// 虚拟列表只渲染视口附近的行；滚到当前页尾部后能看到「加载更新的消息」入口
	d.listEl.ScrollToEnd()
	tt.Frame()
	if !tt.HasText("加载更新的消息") {
		t.Fatal("no load-newer entry at the end of an earlier window")
	}
	// 看着远处时来的新消息不接上来
	d.merge(discView{Discussion: d.info, Messages: []discMessage{{ID: "new", Seq: 5000, Kind: "user", Body: "new"}}})
	if d.msg("new") != nil {
		t.Fatal("new message appended to an earlier window")
	}
}

// 一直往前翻：读进来的消息不超过 discWindow，丢掉的那头的 Markdown 缓存一起放掉，之后能往后翻回来。
func TestDiscussionWindowBounded(t *testing.T) {
	a, tt, f := discTester(t, map[string]rpc.Handler{"discussion.show": msgPages(2000)})
	for i := range a.disc.d.msgs {
		a.disc.d.msgs[i].Seq += 2000
	}
	a.disc.d.more = true
	a.markDirty()
	tt.Frame()
	for range 14 {
		before := f.count()
		a.loadOlder(a.disc.d.key)
		deadline := time.Now().Add(3 * time.Second)
		for (f.count() == before || a.disc.older) && time.Now().Before(deadline) {
			a.runPending()
			tt.Frame()
			time.Sleep(5 * time.Millisecond)
		}
		tt.Frame()
	}
	d := a.disc.d
	if len(d.msgs) != discWindow || !d.moreAfter || !d.more {
		t.Fatalf("window: %d msgs, more %v, moreAfter %v", len(d.msgs), d.more, d.moreAfter)
	}
	if len(d.md) > len(d.msgs) {
		t.Fatalf("markdown cache kept %d entries for %d messages", len(d.md), len(d.msgs))
	}
	for id := range d.md {
		if d.msg(id) == nil {
			t.Fatalf("markdown cache kept a dropped message %s", id)
		}
	}
	last := d.msgs[len(d.msgs)-1].Seq
	a.loadNewer(d.key)
	deadline := time.Now().Add(3 * time.Second)
	for d.msgs[len(d.msgs)-1].Seq == last && time.Now().Before(deadline) {
		a.runPending()
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	if d.msgs[len(d.msgs)-1].Seq != last+discPage || len(d.msgs) != discWindow {
		t.Fatalf("after newer: last %d len %d", d.msgs[len(d.msgs)-1].Seq, len(d.msgs))
	}
}

// 执行卡的「打开终端」按 worker 终端的实时状态：终端不在了就不给。
func TestDiscussionLiveTerminal(t *testing.T) {
	a, tt, _ := discTester(t)
	n := countText(tt, "打开终端")
	if n == 0 {
		t.Fatal("no open-terminal button")
	}
	a.disc.d.live = map[string]string{"t9": "gone", "t5": "working"}
	a.markDirty()
	tt.Frame()
	// t9（已完成，一行里的链接）和 t5（进行中，卡片上的按钮）各有一个；关掉 t9 后只剩 t5 那张的
	if m := countText(tt, "打开终端"); m == 0 || m >= n {
		t.Fatalf("open-terminal buttons %d → %d after t9 closed", n, m)
	}
}

// 粘贴图片写的临时文件：发出去或从草稿去掉后删掉；别的文件不碰。
func TestRemovePasted(t *testing.T) {
	pasted := filepath.Join(os.TempDir(), fmt.Sprintf("%s%d.png", pastePrefix, time.Now().UnixNano()))
	other := filepath.Join(t.TempDir(), pastePrefix+"x.png")
	os.WriteFile(pasted, []byte("x"), 0o600)
	os.WriteFile(other, []byte("x"), 0o600)
	removePasted([]string{pasted, other})
	if _, err := os.Stat(pasted); err == nil {
		t.Fatal("pasted temp file kept")
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("removed a file that was not pasted")
	}
}

// 加成员失败（加入的讨论里房主没回应）：表单和请求 ID 都留着，原样重试用同一个 ID；成功才关掉，新开表单换 ID。
func TestDiscussionMemberFormKeepsRequestOnFailure(t *testing.T) {
	var mu sync.Mutex
	var ids []string
	fail := true
	a, tt, _ := discTester(t, map[string]rpc.Handler{"discussion.member.add": func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct{ ClientID string }
		json.Unmarshal(raw, &p)
		mu.Lock()
		defer mu.Unlock()
		ids = append(ids, p.ClientID)
		if fail {
			fail = false
			return nil, rpc.Errorf(rpc.CodeConflict, "the host did not answer (connection to the host closed); it may or may not have done this")
		}
		return map[string]any{"id": "dmb_new"}, nil
	}})
	submit := func() {
		t.Helper()
		if err := tt.Click("添加"); err != nil {
			t.Fatalf("%v; texts %v", err, tt.Texts())
		}
		deadline := time.Now().Add(3 * time.Second)
		for a.runPending(); a.disc.form.busy && time.Now().Before(deadline); a.runPending() {
			tt.Frame()
			time.Sleep(5 * time.Millisecond)
		}
		tt.Frame()
	}
	a.openMemberForm(a.disc.d, "")
	a.disc.form.name = "Win Agent"
	a.markDirty()
	tt.Frame()
	submit()
	if !a.disc.form.open || a.disc.form.name != "Win Agent" || a.err == "" {
		t.Fatalf("form after a failure: open=%v name=%q err=%q", a.disc.form.open, a.disc.form.name, a.err)
	}
	submit()
	if a.disc.form.open {
		t.Fatal("form still open after success")
	}
	mu.Lock()
	got := slices.Clone(ids)
	mu.Unlock()
	if len(got) != 2 || got[0] == "" || got[0] != got[1] {
		t.Fatalf("request ids %v, want the same one twice", got)
	}
	first := a.disc.form.client
	a.openMemberForm(a.disc.d, "")
	if a.disc.form.client == "" || a.disc.form.client == first {
		t.Fatalf("new form reused request id %q", first)
	}
}

// 提交了还没结果时表单不能改；结果回来时表单若已经不是发出去的那份（比如没被禁用的途径改了），成功也不关，
// 免得关掉没发出去的修改。
func TestDiscussionMemberFormLockedWhileSubmitting(t *testing.T) {
	release := make(chan struct{})
	a, tt, _ := discTester(t, map[string]rpc.Handler{"discussion.member.add": func(ctx context.Context, raw json.RawMessage) (any, error) {
		<-release
		return map[string]any{"id": "dmb_new"}, nil
	}})
	a.openMemberForm(a.disc.d, "")
	a.disc.form.name = "Win Agent"
	a.markDirty()
	tt.Frame()
	if err := tt.Click("添加"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !a.disc.form.busy {
		t.Fatal("not submitting")
	}
	// 提交期间输入框禁用：点职责框打字改不了
	if err := tt.Click("在讨论里的职责（可选），如：负责安全审查"); err != nil {
		t.Fatal(err)
	}
	tt.Type("edited")
	tt.Frame()
	if a.disc.form.role != "" {
		t.Fatalf("role changed while submitting: %q", a.disc.form.role)
	}
	// 绕过界面改了表单：成功回来也不关，改动留在表单里
	a.disc.form.role = "changed after sending"
	close(release)
	deadline := time.Now().Add(3 * time.Second)
	for a.runPending(); a.disc.form.busy && time.Now().Before(deadline); a.runPending() {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	tt.Frame()
	if !a.disc.form.open || a.disc.form.role != "changed after sending" {
		t.Fatalf("late success closed a form holding unsent changes: open=%v role=%q", a.disc.form.open, a.disc.form.role)
	}
}

// 在输入框里打 @ 弹出候选：上下选、回车选中自己的 Agent，@ 和打的字从正文里去掉、接收者换成它；Esc 关掉后不再弹。
func TestDiscussionAtSuggestions(t *testing.T) {
	a, tt, f := discTester(t)
	if err := tt.Click("消息（↩ 发送，⇧↩ 换行）"); err != nil {
		t.Fatal(err)
	}
	// 候选弹出来时名字比平时多出现一次
	base := map[string]int{"Claude 方案": countText(tt, "Claude 方案"), "Codex 复核": countText(tt, "Codex 复核")}
	tt.Type("请 @co")
	tt.Frame()
	if countText(tt, "Codex 复核") != base["Codex 复核"]+1 || countText(tt, "Claude 方案") != base["Claude 方案"] {
		t.Fatalf("suggestions after @co: %v", tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	for range 3 {
		tt.Frame()
	}
	if !slices.Equal(a.disc.targets, []string{"mb2"}) || a.disc.text != "请 " {
		t.Fatalf("after pick: targets %v text %q", a.disc.targets, a.disc.text)
	}
	tt.Type("看下")
	tt.Key(ui.Cmd, ui.KeyEnter)
	if p := waitCall(t, tt, f, "discussion.post"); p["target"] != "mb2" || p["body"] != "请 看下" {
		t.Fatalf("post params %+v", p)
	}
	for range 3 {
		a.runPending()
		tt.Frame()
	}
	// Esc 关掉这一次 @，接着打字也不再弹；新打一个 @ 又弹
	tt.Type("@")
	tt.Frame()
	if countText(tt, "Claude 方案") != base["Claude 方案"]+1 {
		t.Fatalf("suggestions after @: %v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Type("c")
	tt.Frame()
	if countText(tt, "Claude 方案") != base["Claude 方案"] {
		t.Fatal("suggestions reopened after Esc")
	}
	tt.Type(" @")
	tt.Frame()
	if countText(tt, "Claude 方案") != base["Claude 方案"]+1 {
		t.Fatalf("suggestions after new @: %v", tt.Texts())
	}
}

// 别人的 Agent：拥有者放开给你时 @ 候选里作为请求执行；没放开时选它只提醒拥有者，名字留在正文里。
func TestDiscussionAtOthersAgent(t *testing.T) {
	a, tt, f := discTester(t)
	previewCollab(a, true)
	a.markDirty()
	for range 2 {
		tt.Frame()
	}
	if err := tt.Click("消息（↩ 发送，⇧↩ 换行）"); err != nil {
		t.Fatal(err)
	}
	tt.Type("@Codex")
	tt.Frame()
	if tt.HasText("提醒 Mo 安排") {
		t.Fatalf("allowed agent shown as owner-only: %v", tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	for range 3 {
		tt.Frame()
	}
	if !slices.Equal(a.disc.targets, []string{"mb2"}) {
		t.Fatalf("targets %v", a.disc.targets)
	}
	tt.Type("看下")
	tt.Key(ui.Cmd, ui.KeyEnter)
	if p := waitCall(t, tt, f, "discussion.post"); p["target"] != "mb2" {
		t.Fatalf("post %+v", p)
	}
	for range 3 {
		a.runPending()
		tt.Frame()
	}

	// 收回之后：提示提醒拥有者，选中后 @ 拥有者，名字留在正文里
	a.disc.d.members[1].Access = ""
	a.markDirty()
	tt.Frame()
	tt.Type("@Codex")
	tt.Frame()
	if !tt.HasText("提醒 Mo 安排") {
		t.Fatalf("owner hint missing: %v", tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	for range 3 {
		tt.Frame()
	}
	if len(a.disc.targets) != 0 || a.disc.mention != strings.Repeat("b2", 32) || a.disc.text != "@Codex 复核 " {
		t.Fatalf("after pick: targets %v mention %q text %q", a.disc.targets, a.disc.mention, a.disc.text)
	}
}

// 开着右栏时在列表上点另一个讨论：同一帧里当前讨论已清掉，右栏不能拿空的详情去画（曾在这里崩溃）。
func TestDiscussionSwitchWithPanelOpen(t *testing.T) {
	a, tt, _ := discTester(t)
	a.disc.list[0].Lark, a.disc.list[1].Lark = true, true
	a.markDirty()
	tt.Frame()
	a.disc.searchSeq, a.disc.searchQ = 4, "same query"
	click(t, tt, "显示详情")
	tt.Advance(70 * time.Millisecond)
	if err := tt.Click("IM 重连路径梳理"); err != nil {
		t.Fatalf("click list row: %v; texts %v", err, tt.Texts())
	}
	tt.Frame()
	if a.disc.sel != "fp/d_2" {
		t.Fatalf("selected %q", a.disc.sel)
	}
	if a.disc.searchSeq != 4 || a.disc.searchQ != "" {
		t.Fatalf("switch reused an old search generation or query: %d %q", a.disc.searchSeq, a.disc.searchQ)
	}
	if tt.HasText("更多") || tt.HasText("2 个成员") || tt.HasText("搜索这个讨论") {
		t.Fatal("previous discussion's actions survived the switch")
	}
}

// 成员用的 agent 被停用了（不在可选列表里）：编辑只改职责时不能悄悄换成第一项。
func TestDiscussionMemberFormKeepsUnlistedAgent(t *testing.T) {
	var mu sync.Mutex
	var got string
	a, tt, _ := discTester(t, map[string]rpc.Handler{"discussion.member.update": func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct{ Agent string }
		json.Unmarshal(raw, &p)
		mu.Lock()
		got = p.Agent
		mu.Unlock()
		return map[string]any{"id": "mb2"}, nil
	}})
	mem := a.disc.d.members[1]
	a.disabled = append(a.disabled, mem.Agent)
	a.openMemberForm(a.disc.d, mem.ID)
	a.disc.form.role = "只看测试"
	a.markDirty()
	tt.Frame()
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("%v; texts %v", err, tt.Texts())
	}
	deadline := time.Now().Add(3 * time.Second)
	for a.runPending(); a.disc.form.busy && time.Now().Before(deadline); a.runPending() {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if got != mem.Agent {
		t.Fatalf("agent sent %q, want %q", got, mem.Agent)
	}
}

// 连续打 @ 追加多个成员，发送时带上 targets；引用成员消息自动预选、取消引用恢复。
func TestDiscussionMultiTargetAndQuoteAutoSelect(t *testing.T) {
	a, tt, f := discTester(t)
	if err := tt.Click("消息（↩ 发送，⇧↩ 换行）"); err != nil {
		t.Fatal(err)
	}
	tt.Type("@Claude")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	tt.Type("@Codex")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	for range 3 {
		tt.Frame()
	}
	if !slices.Equal(a.disc.targets, []string{"mb1", "mb2"}) {
		t.Fatalf("expected two targets, got %v", a.disc.targets)
	}
	tt.Type("一起评估")
	tt.Key(ui.Cmd, ui.KeyEnter)
	p := waitCall(t, tt, f, "discussion.post")
	gotTargets, _ := p["targets"].([]any)
	if len(gotTargets) != 2 || gotTargets[0] != "mb1" || gotTargets[1] != "mb2" {
		t.Fatalf("post targets %+v", p)
	}

	// 清空接收者后引用成员回复：自动预选该成员；取消引用时自动撤回
	a.disc.clearRecipients()
	var replyMsg discMessage
	for _, msg := range a.disc.d.msgs {
		if msg.Kind == "reply" && msg.AuthorMember == "mb1" {
			replyMsg = msg
			break
		}
	}
	a.quoteDiscMessage(a.disc.d, replyMsg)
	if !slices.Equal(a.disc.targets, []string{"mb1"}) || a.disc.autoTarget != "mb1" {
		t.Fatalf("quote auto-select failed: targets=%v auto=%q", a.disc.targets, a.disc.autoTarget)
	}
	a.clearDiscQuote()
	if len(a.disc.targets) != 0 || a.disc.autoTarget != "" {
		t.Fatalf("clear quote did not clear auto target: targets=%v auto=%q", a.disc.targets, a.disc.autoTarget)
	}

	// 如果用户手动追加了其他成员，取消引用时保留用户的选择
	a.quoteDiscMessage(a.disc.d, replyMsg)
	a.disc.addTarget("mb2", discMaxTargets)
	a.clearDiscQuote()
	if !slices.Equal(a.disc.targets, []string{"mb1", "mb2"}) {
		t.Fatalf("manual target lost after clear quote: %v", a.disc.targets)
	}
}

// 执行卡片显示实时进度与可折叠过程按钮，点开后向本机拉取 discussion.execution.trace 并展示步骤。
func TestDiscussionExecProgressAndTraceToggle(t *testing.T) {
	a, tt, f := discTester(t, map[string]rpc.Handler{
		"discussion.execution.trace": func(ctx context.Context, raw json.RawMessage) (any, error) {
			return map[string]any{
				"execId":     "x2",
				"eventCount": 2,
				"finalized":  false,
				"summary": map[string]any{
					"commands": 1,
					"tools":    1,
					"events": []map[string]any{
						{"kind": "tool", "name": "Read", "detail": "internal/app/discussions.go"},
						{"kind": "cli", "name": "shell", "detail": "go test ./internal/app"},
					},
				},
			}, nil
		},
	})
	now := time.Now().Add(-15 * time.Second)
	x := a.disc.d.execs["x2"]
	x.State, x.StartedAt, x.EndedAt = "running", &now, nil
	a.disc.d.execs["x2"] = x
	a.disc.d.progress = map[string]discProgress{
		"x2": {Tool: "Bash", ToolInput: "go test ./internal/app", Subagents: 1},
	}
	a.markDirty()
	for range 3 {
		tt.Frame()
	}
	if !tt.HasText("go test ./internal/app") || !tt.HasText("1 个子代理") {
		t.Fatalf("live progress not rendered: %v", tt.Texts())
	}
	if err := tt.Click("过程"); err != nil {
		t.Fatalf("click trace toggle: %v; texts %v", err, tt.Texts())
	}
	waitCall(t, tt, f, "discussion.execution.trace")
	for range 4 {
		a.runPending()
		tt.Frame()
	}
	if !tt.HasText("internal/app/discussions.go") {
		t.Fatalf("trace panel did not render events: %v", tt.Texts())
	}
}

// 飞书卡片 2.0 轻融合：内嵌权限审批卡、排队卡「中止前序并执行」、单选自适应纵向排布与已回答回显、回复轻灰尾注与独立过程展开。
func TestDiscussionCardV2Fusion(t *testing.T) {
	if discShouldStackChoices([]string{"继续", "跳过"}) {
		t.Fatal("2 short choices should stay horizontal")
	}
	if !discShouldStackChoices([]string{"A", "B", "C", "D"}) {
		t.Fatal("4 choices should stack vertically")
	}
	if !discShouldStackChoices([]string{"先拆分接口层再统一迁移历史数据", "跳过"}) {
		t.Fatal("long choice should stack vertically")
	}
	if got := discExecModelLabel(discExec{Agent: "claude", Model: "claude-opus-4-6", Effort: "high"}); got != "claude-opus-4-6 (high)" {
		t.Fatalf("discExecModelLabel = %q, want claude-opus-4-6 (high)", got)
	}
	if got := discExecModelLabel(discExec{Agent: "claude", Model: "claude-opus-4-6 (high)", Effort: "high"}); got != "claude-opus-4-6 (high)" {
		t.Fatalf("discExecModelLabel duplicated effort: %q", got)
	}

	var permCalls []map[string]any
	var mu sync.Mutex
	a, tt, f := discTester(t, map[string]rpc.Handler{
		"discussion.permission.decide": func(ctx context.Context, raw json.RawMessage) (any, error) {
			var p map[string]any
			json.Unmarshal(raw, &p)
			mu.Lock()
			permCalls = append(permCalls, p)
			mu.Unlock()
			return map[string]any{"decided": true}, nil
		},
		"discussion.interrupt_prev": func(ctx context.Context, raw json.RawMessage) (any, error) {
			return map[string]any{"state": "queued"}, nil
		},
		"discussion.execution.trace": func(ctx context.Context, raw json.RawMessage) (any, error) {
			return map[string]any{
				"execId":     "x1",
				"eventCount": 2,
				"finalized":  true,
				"summary": map[string]any{
					"tools": 2,
					"events": []map[string]any{
						{"kind": "tool", "name": "Read", "detail": "internal/app/disctrace.go"},
					},
				},
			}, nil
		},
	})

	// 1. 回复轻灰尾注（模型/耗时/独立过程展开）
	t0 := time.Now().Add(-12 * time.Second)
	t1 := t0.Add(12 * time.Second)
	x1 := a.disc.d.execs["x1"]
	x1.State, x1.Agent, x1.Model, x1.Effort = "done", "claude", "claude-opus-4-6", "high"
	x1.StartedAt, x1.EndedAt, x1.TraceCount = &t0, &t1, 2
	a.disc.d.execs["x1"] = x1

	// 2. 运行中执行卡内嵌工具权限审批卡 + 同成员排队卡「中止前序并执行」
	now := time.Now().Add(-5 * time.Second)
	x2 := a.disc.d.execs["x2"]
	x2.State, x2.Agent, x2.Model, x2.Effort, x2.StartedAt, x2.EndedAt = "running", "claude", "claude-opus-4-6", "high", &now, nil
	a.disc.d.execs["x2"] = x2
	a.disc.d.perms = []discPerm{{
		ID: "perm_1", ExecID: "x2", Worker: x2.Worker, Member: x2.Member, Agent: "claude",
		Tool: "Bash", Summary: "git push origin main", RuleLabel: "Bash: git push", CreatedAt: now,
	}}
	// 追加两条发给同成员的排队请求（仅队首显示「中止前序并执行」），以及已回答（保留 -O2 前缀）/待回答两个问题
	a.disc.d.msgs = append(a.disc.d.msgs,
		discMessage{ID: "m_q_ans", Seq: 50, Kind: "question", AuthorMember: "mb1", AuthorName: "Claude", Execution: "x1", Question: "q_ans", Body: "走哪条方案？", Choices: []string{"-O2 走方案 B", "方案 A"}, CreatedAt: now},
		discMessage{ID: "m_a_ans", Seq: 51, Kind: "answer", AuthorName: "你", Question: "q_ans", Body: "-O2 走方案 B", CreatedAt: now},
		discMessage{ID: "m_q_stack", Seq: 52, Kind: "question", AuthorMember: "mb2", AuthorName: "Codex", Execution: "x2", Question: "q_stack", Body: "选哪一项？", Choices: []string{"选项一", "选项二", "选项三", "选项四"}, CreatedAt: now},
		discMessage{ID: "m_queued", Seq: 53, Kind: "user", Target: x2.Member, TargetName: "Codex", Body: "加急任务", CreatedAt: now},
		discMessage{ID: "m_queued_2", Seq: 54, Kind: "user", Target: x2.Member, TargetName: "Codex", Body: "后续排队任务", CreatedAt: now.Add(time.Second)},
	)
	a.disc.d.execs["x_q_wait"] = discExec{ID: "x_q_wait", Message: "m_queued", Member: x2.Member, Agent: x2.Agent, State: "queued", CreatedAt: now}
	a.disc.d.execs["x_q_later"] = discExec{ID: "x_q_later", Message: "m_queued_2", Member: x2.Member, Agent: x2.Agent, State: "queued", CreatedAt: now.Add(time.Second)}
	// 使 m_q_stack 所在执行为 waiting，验证纵向单选按钮
	x2w := a.disc.d.execs["x2"]
	x2w.State = "waiting"
	a.disc.d.execs["x2"] = x2w
	a.markDirty()
	tt.Frame()
	a.disc.d.listEl.ScrollToEnd()
	for range 4 {
		tt.Frame()
	}

	// 验证内嵌权限卡、仅队首排队卡展示「中止前序并执行」以及保留前缀符号的已回答回显
	for _, want := range []string{"需要审批", "git push origin main", "本会话允许同类", "拒绝", "中止前序并执行", "已回答：-O2 走方案 B", "选项四"} {
		if !tt.HasText(want) {
			t.Fatalf("missing %q in texts: %v", want, tt.Texts())
		}
	}
	if n := countText(tt, "中止前序并执行"); n != 1 {
		t.Fatalf("expected only head queued card to render interrupt-prev button, got count=%d", n)
	}

	// 点击「本会话允许同类」
	if err := tt.Click("本会话允许同类"); err != nil {
		t.Fatalf("click allow_session: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(permCalls)
		mu.Unlock()
		if n > 0 && !a.disc.permBusy["perm_1"] {
			break
		}
		a.runPending()
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	if len(permCalls) != 1 || permCalls[0]["permId"] != "perm_1" || permCalls[0]["behavior"] != "allow_session" {
		t.Fatalf("unexpected perm decide call: %+v", permCalls)
	}
	mu.Unlock()

	// 点击「中止前序并执行」
	if err := tt.Click("中止前序并执行"); err != nil {
		t.Fatalf("click interrupt prev: %v", err)
	}
	p := waitCall(t, tt, f, "discussion.interrupt_prev")
	if p["execution"] != "x_q_wait" || p["prevExec"] != "x2" {
		t.Fatalf("unexpected interrupt_prev params: %+v", p)
	}

	// 移除请求消息 m2 后触发 trim，验证 x1 通过 Reply ID 保留且回复尾注「过程 (2)」点击真正展开 reply-x1 而非 x1
	var kept []discMessage
	var replyID string
	for _, msg := range a.disc.d.msgs {
		if msg.ID == x1.Message {
			continue
		}
		if msg.Kind == "reply" && msg.Execution == "x1" {
			replyID = msg.ID
		}
		kept = append(kept, msg)
	}
	x1r := a.disc.d.execs["x1"]
	x1r.Reply = replyID
	a.disc.d.execs["x1"] = x1r
	a.disc.d.msgs = kept
	a.disc.d.trim(false)
	a.markDirty()
	tt.Frame()
	a.disc.d.listEl.ScrollTo(0, style.Start)
	for range 4 {
		tt.Frame()
	}
	if !tt.HasText("claude-opus-4-6 (high)") || !tt.HasText("过程 (2)") {
		t.Fatalf("reply footer missing model or trace toggle after request trimmed: %v", tt.Texts())
	}
	if err := tt.Click("过程 (2)"); err != nil {
		t.Fatalf("click reply trace toggle: %v", err)
	}
	waitCall(t, tt, f, "discussion.execution.trace")
	for range 4 {
		a.runPending()
		tt.Frame()
	}
	if !a.disc.traceOpen["reply-x1"] || a.disc.traceOpen["x1"] {
		t.Fatalf("expected independent reply-x1 trace open, got traceOpen=%+v", a.disc.traceOpen)
	}
	if !tt.HasText("internal/app/disctrace.go") {
		t.Fatalf("reply inline trace did not expand: %v", tt.Texts())
	}
}
