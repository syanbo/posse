package term

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"posse/internal/vt"
)

func TestEchoAndQueries(t *testing.T) {
	// 程序发出设备查询并等待回复：常驻进程内的终端内核必须应答
	script := `stty raw -echo; printf '\033[c'; IFS= read -t 2 -r -d c a; stty sane; echo "reply=${a#?} 你好"`
	tm, err := Start(Options{ID: "t_test", Dir: t.TempDir(), Command: []string{"/bin/bash", "--norc", "-c", script}})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)
	select {
	case <-tm.Exited():
	case <-time.After(10 * time.Second):
		t.Fatal("program did not exit")
	}
	time.Sleep(100 * time.Millisecond)
	text := strings.Join(tm.Lines(), "\n")
	if !strings.Contains(text, "reply=[?") || !strings.Contains(text, "你好") {
		t.Fatalf("unexpected output:\n%s", text)
	}
	if tm.ExitCode() != 0 {
		t.Fatalf("exit code %d", tm.ExitCode())
	}
}

func TestAnswersColorQueries(t *testing.T) {
	// 没有界面接入时，内核按系统外观的那套颜色应答背景色查询（Codex 启动时查）和深浅查询
	if err := loadLib(); err != nil {
		t.Skip(err)
	}
	tm := newTerminal(Options{})
	emu, err := tm.newEmu(80, 24, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer emu.Free()
	emu.Write([]byte("\x1b]11;?\x1b\\\x1b[?996n"))
	var got string
	for len(tm.replies) > 0 {
		got += string(<-tm.replies)
	}
	bg := tm.Colors().Background
	want := fmt.Sprintf("\x1b]11;rgb:%02x%02x/%02x%02x/%02x%02x", bg.R, bg.R, bg.G, bg.G, bg.B, bg.B)
	scheme := "\x1b[?997;2n"
	if tm.Colors().Dark() {
		scheme = "\x1b[?997;1n"
	}
	if !strings.Contains(got, want) || !strings.Contains(got, scheme) {
		t.Fatalf("replies %q, want %q and %q", got, want, scheme)
	}
}

func TestSetColorsAnswers(t *testing.T) {
	// 窗口报来另一套配色后，内核照它应答背景色、深浅和调色板查询；重建内核也沿用
	if err := loadLib(); err != nil {
		t.Skip(err)
	}
	tm := newTerminal(Options{})
	want := DefaultColors(!tm.Colors().Dark())
	want.Palette[1] = vt.RGB{R: 0x12, G: 0x34, B: 0x56}
	tm.SetColors(want)
	emu, err := tm.newEmu(80, 24, 0)
	if err != nil {
		t.Fatal(err)
	}
	tm.emu = emu
	defer emu.Free()
	emu.Write([]byte("\x1b]11;?\x1b\\\x1b]4;1;?\x1b\\\x1b[?996n"))
	var got string
	for len(tm.replies) > 0 {
		got += string(<-tm.replies)
	}
	bg := want.Background
	for _, w := range []string{
		fmt.Sprintf("\x1b]11;rgb:%02x%02x/%02x%02x/%02x%02x", bg.R, bg.R, bg.G, bg.G, bg.B, bg.B),
		"\x1b]4;1;rgb:1212/3434/5656",
		map[bool]string{true: "\x1b[?997;1n", false: "\x1b[?997;2n"}[want.Dark()],
	} {
		if !strings.Contains(got, w) {
			t.Fatalf("replies %q, want %q", got, w)
		}
	}
}

func TestColorsJSON(t *testing.T) {
	c := DefaultColors(true)
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"background":"#20201e"`) || !strings.Contains(string(b), `"palette":["#000000","#cd3131"`) {
		t.Fatalf("json %s", b)
	}
	var back Colors
	if err := json.Unmarshal(b, &back); err != nil || back != c {
		t.Fatalf("round trip %+v %v", back, err)
	}
	if !c.Dark() || DefaultColors(false).Dark() {
		t.Fatal("Dark() wrong")
	}
	// 带可选光标色时往返保持一致，未带时向后兼容不输出 cursor 字段。
	if strings.Contains(string(b), `"cursor"`) {
		t.Fatalf("unexpected cursor field when unset: %s", b)
	}
	c.Cursor = vt.RGB{R: 0xD9, G: 0x77, B: 0x57}
	c.HasCursor = true
	b2, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b2), `"cursor":"#d97757"`) {
		t.Fatalf("expected cursor in json: %s", b2)
	}
	var back2 Colors
	if err := json.Unmarshal(b2, &back2); err != nil || back2 != c {
		t.Fatalf("cursor round trip %+v %v", back2, err)
	}
}

func TestEnvironStripsHostAgentVars(t *testing.T) {
	t.Setenv("ORCA_PANE_KEY", "x")
	t.Setenv("CLAUDECODE", "1")
	// 从 agent 的工具调用里拉起 Posse.app 时带进来的非交互环境
	t.Setenv("NO_COLOR", "1")
	t.Setenv("FORCE_COLOR", "0")
	t.Setenv("GIT_EDITOR", "true")
	t.Setenv("GROK_AGENT", "1")
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "parent-session")
	t.Setenv("ANTIGRAVITY_LS_ADDRESS", "parent-server")
	t.Setenv("AGY_CLI_DATA_DIR", "/parent")
	t.Setenv("GRADLE_OPTS", "-Dorg.gradle.console=plain")
	t.Setenv("MAVEN_OPTS", "-Xmx2g")
	env := strings.Join(Environ([]string{"POSSE_TERMINAL_ID=t_1"}), "\n")
	if !strings.Contains(env, "MAVEN_OPTS=-Xmx2g") {
		t.Fatal("user's MAVEN_OPTS dropped")
	}
	for _, bad := range []string{"ORCA_PANE_KEY=", "CLAUDECODE=", "NO_COLOR=", "FORCE_COLOR=", "GIT_EDITOR=", "GROK_AGENT=", "ANTIGRAVITY_", "AGY_CLI_", "GRADLE_OPTS="} {
		if strings.Contains(env, bad) {
			t.Fatalf("environment leaks %s", bad)
		}
	}
	if !strings.Contains(env, "POSSE_TERMINAL_ID=t_1") || !strings.Contains(env, "TERM=xterm-256color") {
		t.Fatal("missing expected variables")
	}
	// 程序据此把 [Image #N]、路径输出成超链接；外面设的值（比如 0）不能盖过它
	t.Setenv("FORCE_HYPERLINK", "0")
	env = strings.Join(Environ(nil), "\n")
	if !strings.Contains(env, "FORCE_HYPERLINK=1") || strings.Contains(env, "FORCE_HYPERLINK=0") {
		t.Fatalf("FORCE_HYPERLINK not forced on: %q", env)
	}
}

func TestContainsTextMatchesLines(t *testing.T) {
	script := `printf 'alpha beta   \n\tgamma\t\n\nlast line'; sleep 5`
	tm, err := Start(Options{ID: "t_text", Dir: t.TempDir(), Command: []string{"/bin/sh", "-c", script}, Cols: 40, Rows: 10})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)
	deadline := time.Now().Add(5 * time.Second)
	for !tm.ContainsText("last line") {
		if time.Now().After(deadline) {
			t.Fatalf("output never appeared:\n%s", strings.Join(tm.Lines(), "\n"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, sub := range []string{"alpha", "beta", "beta ", "beta   ", "\tgamma", "gamma\t", "a\n", "beta\n\tgamma", "last line", "missing", " "} {
		want := false
		for _, l := range tm.Lines() {
			if strings.Contains(l, sub) {
				want = true
			}
		}
		if got := tm.ContainsText(sub); got != want {
			t.Errorf("ContainsText(%q) = %v, want %v", sub, got, want)
		}
	}
	if c, r := tm.Size(); c != 40 || r != 10 {
		t.Fatalf("Size = %d, %d", c, r)
	}
	tm.Resize(50, 12)
	if c, r := tm.Size(); c != 50 || r != 12 {
		t.Fatalf("Size after resize = %d, %d", c, r)
	}
}

// 不取输出的接入者排队字节数有上限，超过后被断开。
func TestStalledSubscriberIsBounded(t *testing.T) {
	tm, err := Start(Options{ID: "t_flood", Dir: t.TempDir(), Command: []string{"/bin/sh", "-c", `head -c 12000000 /dev/zero | tr '\0' x`}})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)
	_, sub := tm.Attach(0, 0)
	select {
	case <-tm.Exited():
	case <-time.After(20 * time.Second):
		t.Fatal("program did not exit")
	}
	total := 0
	for chunk := range sub.C {
		total += len(chunk)
	}
	if total > maxQueuedBytes || total == 0 {
		t.Fatalf("stalled subscriber got %d bytes queued", total)
	}
}

// Clear 清掉屏幕和回滚区：之后的快照、行里都没有旧内容，接入者收到同样的清屏；redraw 时程序收到 Ctrl+L。
func TestClear(t *testing.T) {
	script := `seq 1 200; stty raw -echo; od -An -c -N1`
	tm, err := Start(Options{ID: "t_clear", Dir: t.TempDir(), Command: []string{"/bin/sh", "-c", script}, Cols: 40, Rows: 10})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)
	deadline := time.Now().Add(5 * time.Second)
	for !tm.ContainsText("200") {
		if time.Now().After(deadline) {
			t.Fatal("output never appeared")
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond) // 等 stty 生效
	_, sub := tm.Attach(0, 0)
	if err := tm.Clear(true); err != nil {
		t.Fatal(err)
	}
	if got := <-sub.C; string(got) != string(clearSeq) {
		t.Fatalf("subscriber got %q", got)
	}
	for _, l := range tm.Lines() {
		if strings.TrimSpace(l) != "" && !strings.Contains(l, "\\f") && !strings.Contains(l, "014") {
			t.Fatalf("old output left after clear: %q", tm.Lines())
		}
	}
	deadline = time.Now().Add(5 * time.Second)
	for !tm.ContainsText(`\f`) && !tm.ContainsText("014") {
		if time.Now().After(deadline) {
			t.Fatalf("program never got Ctrl+L: %q", tm.Lines())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// 电脑收回尺寸：放掉手机的占用、按界面最后要的尺寸重排；手机之后离开不再改尺寸。
func TestReclaimSize(t *testing.T) {
	tm, err := Start(Options{ID: "t_r", Dir: t.TempDir(), Cols: 100, Rows: 30, Command: []string{"/bin/sh", "-c", "sleep 5"}})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)
	tm.HoldSize("phone", 40, 20)
	tm.Resize(120, 32) // 手机看着时界面改了窗口大小，先记下
	if !tm.SizeHeld() {
		t.Fatal("held")
	}
	if c, r := tm.Size(); c != 40 || r != 20 {
		t.Fatalf("phone size %dx%d", c, r)
	}
	tm.ReclaimSize()
	if c, r := tm.Size(); tm.SizeHeld() || c != 120 || r != 32 {
		t.Fatalf("reclaimed %dx%d held %v", c, r, tm.SizeHeld())
	}
	tm.ReleaseSize("phone")
	if c, r := tm.Size(); c != 120 || r != 32 {
		t.Fatalf("after phone left %dx%d", c, r)
	}
}

func TestWatchCarriesPartialSequence(t *testing.T) {
	// 先输出半个 SGR 序列，等它被读进内核后接入，再输出后半截
	script := `printf '\033[3'; sleep 1; printf '1mRED\033[0m'; sleep 5`
	tm, err := Start(Options{ID: "t_tail", Dir: t.TempDir(), Command: []string{"/bin/sh", "-c", script}})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)
	deadline := time.Now().Add(5 * time.Second)
	for {
		tm.smu.Lock()
		n := len(tm.tail)
		tm.smu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("partial sequence never arrived")
		}
		time.Sleep(20 * time.Millisecond)
	}
	snap, sub := tm.Watch()
	defer tm.Detach(sub)
	if !strings.HasSuffix(string(snap), "\x1b[3") {
		t.Fatalf("snapshot does not end with the partial sequence: %q", snap[max(0, len(snap)-20):])
	}
	select {
	case rest := <-sub.C:
		if !strings.HasPrefix(string(rest), "1mRED") {
			t.Fatalf("rest %q", rest)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("rest never arrived")
	}
}

// 程序忙着不读输入时，滚轮报告不往快满的 PTY 输入队列里写：写满会在报告中间截断，
// 程序读到结尾单独的 ESC，后半截成了键入的字。按下、松开和键盘输入照常写；
// 队列空着时一次带着多条报告的写入也照常写。
func TestMouseReportsNotCutWhenProgramBusy(t *testing.T) {
	script := `stty raw -echo; printf 'ready\r\n'; sleep 1; perl -e 'use IO::Select; $s = IO::Select->new(\*STDIN); $b = ""; $cut = 0; while ($s->can_read(0.3)) { sysread(STDIN, $c, 4096) or last; $cut++ if $c !~ /[Mmx]$/; $b .= $c } $w = () = $b =~ /\e\[<65;54;9M/g; $b =~ s/\e\[<65;54;9M//g; $b =~ s/\e/^[/g; print "got=[$b] cut=$cut batch=" . ($w >= 30 ? 1 : 0) . "\r\n"'; stty sane`
	tm, err := Start(Options{ID: "t_busy", Dir: t.TempDir(), Command: []string{"/bin/bash", "--norc", "-c", script}})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)
	deadline := time.Now().Add(5 * time.Second)
	for !tm.ContainsText("ready") {
		if time.Now().After(deadline) {
			t.Fatal("program never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	tm.Send([]byte(strings.Repeat("\x1b[<65;54;9M", 30)))
	for range 300 {
		tm.Send([]byte("\x1b[<65;54;9M"))
	}
	tm.Send([]byte("\x1b[<0;5;5M"))
	tm.Send([]byte("\x1b[<0;5;5m"))
	tm.Send([]byte("x"))
	select {
	case <-tm.Exited():
	case <-time.After(10 * time.Second):
		t.Fatal("program did not exit")
	}
	time.Sleep(100 * time.Millisecond)
	// 每次读到的都在报告的边界上，一次写的 30 条都在，去掉滚轮报告后剩下按下、松开和键入的 x
	if want := "got=[^[[<0;5;5M^[[<0;5;5mx] cut=0 batch=1"; !tm.ContainsText(want) {
		t.Fatalf("want %s, screen:\n%s", want, strings.Join(tm.Lines(), "\n"))
	}
}

func TestLossyMouse(t *testing.T) {
	for _, c := range []struct {
		in   string
		want bool
	}{
		{"\x1b[<64;53;8M", true},              // 滚轮
		{"\x1b[<65;54;9M\x1b[<35;1;1M", true}, // 滚轮加移动
		{"\x1b[<32;3;4M", true},               // 按着左键拖动
		{"\x1b[<0;5;5M", false},               // 按下
		{"\x1b[<0;5;5m", false},               // 松开
		{"\x1b[<64;1;1M\x1b[<0;1;1m", false},  // 混着松开
		{"\x1b[M`!!", true},                   // X10 滚轮（96-32=64）
		{"\x1b[M !!", false},                  // X10 按下
	} {
		if got := lossyMouse([]byte(c.in)); got != c.want {
			t.Errorf("lossyMouse(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

// 认整段是不是鼠标报告：X10 第 96 列以后的坐标字节在 0x80 以上，也要认得出。
func TestIsMouseReport(t *testing.T) {
	for _, c := range []struct {
		in   string
		want bool
	}{
		{"\x1b[<64;53;8M", true},
		{"\x1b[<0;5;5m\x1b[<35;1;1M", true},
		{"\x1b[M`!!", true},
		{"\x1b[M`\xa0\x30", true},              // 第 128 列
		{"\x1b[M#\xff\xff\x1b[<64;1;1M", true}, // 最远的格子接着 SGR
		{"\x1b[M`!", false},                    // 截断
		{"\x1b[<64;53;8Mx", false},             // 后面跟着字
		{"abc", false},
		{"", false},
	} {
		if got := isMouseReport([]byte(c.in)); got != c.want {
			t.Errorf("isMouseReport(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestNonTypingInputDoesNotUpdateLastInput(t *testing.T) {
	for _, c := range []struct {
		in   string
		want bool
	}{
		{"", true},
		{"\x1b[I", true},
		{"\x1b[O", true},
		{"\x1b[I\x1b[<35;10;20M", true},
		{"\x1b[O\x1b[M`!!", true},
		{"\x1b[Ia", false},
		{"hello", false},
		{"\r", false},
	} {
		if got := isNonTypingInput([]byte(c.in)); got != c.want {
			t.Errorf("isNonTypingInput(%q) = %v, want %v", c.in, got, c.want)
		}
	}
	tm, err := Start(Options{ID: "t_lastinput", Dir: t.TempDir(), Command: []string{"/bin/cat"}})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)

	if err := tm.Send([]byte("\x1b[I")); err != nil {
		t.Fatal(err)
	}
	if err := tm.Send([]byte("\x1b[<35;10;20M")); err != nil {
		t.Fatal(err)
	}
	if !tm.LastInput().IsZero() {
		t.Fatalf("mouse/focus reports must not update LastInput, got %v", tm.LastInput())
	}
	if err := tm.Send([]byte("a")); err != nil {
		t.Fatal(err)
	}
	if tm.LastInput().IsZero() {
		t.Fatal("typing input must update LastInput")
	}
}

// 程序退出前不再读输入、鼠标跟踪还开着时，鼠标移动的报告堆在 PTY 里；程序关掉鼠标跟踪时丢掉它们，
// 后面的 shell 读不到一串"35;12;8M"。最后写进去的是键盘输入时不丢。
func TestMouseReportsDroppedWhenTrackingEnds(t *testing.T) {
	for _, c := range []struct {
		name, after, want string
	}{
		{"mouse", "", "got=[]"},
		{"typed", "x", "8Mx]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// 开鼠标跟踪后睡一会儿（这时不读输入），关掉跟踪，再读 PTY 里剩下的
			script := `stty raw -echo; printf '\033[?1000h\033[?1003h\033[?1006hready\r\n'; sleep 1; printf '\033[?1006l\033[?1003l\033[?1000l'; sleep 0.5; perl -e 'use IO::Select; $s = IO::Select->new(\*STDIN); $b = ""; while ($s->can_read(0.3)) { sysread(STDIN, $c, 256) or last; $b .= $c } $b =~ s/\e/^[/g; print "got=[$b]\r\n"'; stty sane`
			tm, err := Start(Options{ID: "t_mouse", Dir: t.TempDir(), Command: []string{"/bin/bash", "--norc", "-c", script}})
			if err != nil {
				t.Fatal(err)
			}
			defer tm.Close(time.Second)
			deadline := time.Now().Add(5 * time.Second)
			for !tm.ContainsText("ready") {
				if time.Now().After(deadline) {
					t.Fatal("program never started")
				}
				time.Sleep(10 * time.Millisecond)
			}
			for i := range 5 {
				tm.Send([]byte("\x1b[<35;" + string(rune('1'+i)) + ";8M"))
			}
			if c.after != "" {
				tm.Send([]byte(c.after))
			}
			select {
			case <-tm.Exited():
			case <-time.After(10 * time.Second):
				t.Fatal("program did not exit")
			}
			time.Sleep(100 * time.Millisecond)
			if !tm.ContainsText(c.want) {
				t.Fatalf("want %s, screen:\n%s", c.want, strings.Join(tm.Lines(), "\n"))
			}
		})
	}
}

// 行数变多时把回滚区拉回屏幕：光标不在最后一行（TUI 的输入框下面还有状态行）时 libghostty 只会在底部加空行。
// 尺寸稳定后重建内核，内容贴着底部、光标和内容的相对位置不变；接入者被断开，重新接入拿到的快照重放出来和内核一样
func TestResizePullsBackScrollback(t *testing.T) {
	for _, cols := range []int{100, 200} {
		script := `seq 1 60; printf 'status\033[8A'; sleep 5`
		tm, err := Start(Options{ID: "t_pull", Dir: t.TempDir(), Command: []string{"/bin/sh", "-c", script}, Cols: 100, Rows: 30})
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, "output", func() bool { return tm.ContainsText("status") })
		_, sub := tm.Attach(0, 0)
		tm.Resize(cols, 40)
		if c, r := tm.Size(); c != cols || r != 40 {
			t.Fatalf("size %dx%d", c, r)
		}
		select {
		case got, ok := <-sub.C:
			if ok {
				t.Fatalf("unexpected output %q", got[:min(len(got), 20)])
			}
		case <-time.After(2 * time.Second):
			t.Fatal("subscriber was not kicked")
		}
		if !sub.Kicked() {
			t.Fatal("subscriber not marked kicked")
		}
		tm.smu.Lock()
		_, cy := tm.emu.Cursor()
		last, _ := tm.emu.RowText(39)
		tm.smu.Unlock()
		if cy != 31 || !strings.HasPrefix(string(last), "status") {
			t.Fatalf("cols %d: cursor row %d, last row %q", cols, cy, string(last))
		}
		// 重新接入：快照重放出来和内核一样
		snap, sub2 := tm.Attach(cols, 40)
		peer, err := vt.NewTerminal(cols, 40, vt.Effects{})
		if err != nil {
			t.Fatal(err)
		}
		peer.Write(snap)
		if px, py := peer.Cursor(); py != 31 || px != 6 {
			t.Fatalf("peer cursor (%d,%d)", px, py)
		}
		if got, want := peer.Text(), tm.Lines(); strings.Join(want, "\n") != strings.TrimRight(got, " \n") {
			t.Fatalf("peer differs:\n%s\n---\n%s", got, strings.Join(want, "\n"))
		}
		peer.Free()
		tm.Detach(sub2)
		tm.Close(time.Second)
	}
}

// 光标已经在最后一行时 libghostty 自己会拉回回滚区，不重建、不断开接入者
func TestResizeAtBottomNoResync(t *testing.T) {
	tm, err := Start(Options{ID: "t_pull2", Dir: t.TempDir(), Command: []string{"/bin/sh", "-c", "seq 1 60; sleep 5"}, Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)
	waitFor(t, "output", func() bool { return tm.ContainsText("60") })
	_, sub := tm.Attach(0, 0)
	defer tm.Detach(sub)
	tm.Resize(100, 40)
	select {
	case got := <-sub.C:
		t.Fatalf("unexpected output or close %q", got)
	case <-time.After(400 * time.Millisecond):
	}
	tm.smu.Lock()
	_, cy := tm.emu.Cursor()
	tm.smu.Unlock()
	if cy != 39 {
		t.Fatalf("cursor row %d", cy)
	}
}

// 程序设了滚动区域（自己管着整屏）时不重建
func TestResizeKeepsScrollRegion(t *testing.T) {
	script := `printf '\033[5;25r'; seq 1 60; printf 'status\033[8A'; sleep 5`
	tm, err := Start(Options{ID: "t_pull3", Dir: t.TempDir(), Command: []string{"/bin/sh", "-c", script}, Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)
	waitFor(t, "output", func() bool { return tm.ContainsText("status") })
	_, sub := tm.Attach(0, 0)
	defer tm.Detach(sub)
	tm.Resize(100, 40)
	select {
	case got, ok := <-sub.C:
		t.Fatalf("unexpected output or close %q ok=%v", got, ok)
	case <-time.After(400 * time.Millisecond):
	}
}

// 手机看完离开、改回更高的电脑尺寸时也拉回来
func TestReleaseSizePullsBack(t *testing.T) {
	script := `seq 1 60; printf 'status\033[8A'; sleep 5`
	tm, err := Start(Options{ID: "t_pull4", Dir: t.TempDir(), Command: []string{"/bin/sh", "-c", script}, Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)
	waitFor(t, "output", func() bool { return tm.ContainsText("status") })
	tm.HoldSize("phone", 100, 20)
	_, sub := tm.Attach(0, 0)
	tm.ReleaseSize("phone")
	select {
	case _, ok := <-sub.C:
		if ok {
			t.Fatal("unexpected output")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("subscriber was not kicked")
	}
	// 放开尺寸时先踢开窗口，底部空行要等尺寸稳定后才收。
	deadline := time.Now().Add(2 * time.Second)
	var cy int
	var last string
	for {
		tm.smu.Lock()
		_, cy = tm.emu.Cursor()
		row, _ := tm.emu.RowText(29)
		tm.smu.Unlock()
		last = string(row)
		if cy == 21 && strings.HasPrefix(last, "status") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cursor row %d, last row %q", cy, last)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// 手机占着、放开或电脑收回尺寸时，窗口那路接入要马上断开重新取快照。
// 只改列数、光标在底部时 pullBack 不会踢人；窗口自己拖动改尺寸、手机的只看接入都不踢。
// 占用翻转而格子没变时也踢：窗口按重新握手的结果决定本地格子停不停在常驻进程给的尺寸上。
func TestPhoneSizeKicksController(t *testing.T) {
	tm, err := Start(Options{ID: "t_phonegrid", Dir: t.TempDir(), Command: []string{"/bin/sh", "-c", "sleep 30"}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)
	_, phone := tm.Watch()
	defer tm.Detach(phone)

	_, window := tm.Attach(80, 24)
	_, viewer, _, _ := tm.WatchSize()
	tm.HoldSize("same", 80, 24)
	if !subscriberKicked(t, window) {
		t.Fatal("holding the current size left the window unpinned")
	}
	if viewer.Kicked() || phone.Kicked() {
		t.Fatal("hold without a grid change kicked a quiet watch")
	}
	tm.Detach(viewer)
	if !tm.answer.Load() {
		t.Fatal("kicked window still owns query answers")
	}
	_, window = tm.Attach(0, 0)
	tm.HoldSize("same", 40, 24)
	if !subscriberKicked(t, window) {
		t.Fatal("phone hold left the window on the old grid")
	}
	if phone.Kicked() {
		t.Fatal("phone hold disconnected the phone watch")
	}

	_, window = tm.Attach(0, 0)
	tm.ReleaseSize("same")
	if !subscriberKicked(t, window) {
		t.Fatal("releasing the phone size left the window attached")
	}
	if c, r := tm.Size(); c != 80 || r != 24 {
		t.Fatalf("restored size %dx%d", c, r)
	}

	_, window = tm.Attach(0, 0)
	tm.HoldSize("again", 40, 24)
	if !subscriberKicked(t, window) {
		t.Fatal("second hold did not kick the window")
	}
	_, window = tm.Attach(0, 0)
	tm.ReclaimSize()
	if !subscriberKicked(t, window) {
		t.Fatal("reclaim left the window attached")
	}
	if c, r := tm.Size(); c != 80 || r != 24 {
		t.Fatalf("reclaimed size %dx%d", c, r)
	}

	// 窗口在手机占着时改到和手机一样的尺寸，手机离开时格子不变，窗口仍要重新握手
	tm.HoldSize("equal", 40, 24)
	_, window = tm.Attach(40, 24)
	tm.ReleaseSize("equal")
	if !subscriberKicked(t, window) {
		t.Fatal("release without a grid change left the window pinned")
	}
	if c, r := tm.Size(); c != 40 || r != 24 || tm.SizeHeld() {
		t.Fatalf("released size %dx%d held %v", c, r, tm.SizeHeld())
	}
	tm.Resize(80, 24)

	_, window = tm.Attach(80, 24)
	defer tm.Detach(window)
	_, viewer, _, _ = tm.WatchSize()
	defer tm.Detach(viewer)
	tm.Resize(100, 24)
	if window.Kicked() {
		t.Fatal("the window's own resize disconnected it")
	}
	if !viewer.Kicked() {
		t.Fatal("viewer kept the old grid")
	}
	if phone.Kicked() {
		t.Fatal("window resize disconnected the phone watch")
	}
}

func subscriberKicked(t *testing.T, sub *Subscriber) bool {
	t.Helper()
	if !sub.Kicked() {
		return false
	}
	select {
	case _, ok := <-sub.C:
		if ok {
			t.Fatal("kicked subscriber still delivered output")
		}
	default:
		t.Fatal("kicked subscriber channel still open")
	}
	return true
}

// 程序打开括号粘贴（Claude Code、zsh 都会）后 BracketedPaste 报告为真，关掉后为假
func TestBracketedPasteMode(t *testing.T) {
	script := `printf 'off\n'; sleep 0.3; printf '\033[?2004hon\n'; sleep 0.3; printf '\033[?2004lagain\n'; sleep 5`
	tm, err := Start(Options{ID: "t_paste", Dir: t.TempDir(), Command: []string{"/bin/sh", "-c", script}, Cols: 40, Rows: 10})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)
	waitFor(t, "off", func() bool { return tm.ContainsText("off") })
	if tm.BracketedPaste() {
		t.Fatal("bracketed paste on before the program asked")
	}
	waitFor(t, "on", func() bool { return tm.BracketedPaste() })
	waitFor(t, "again", func() bool { return tm.ContainsText("again") && !tm.BracketedPaste() })
}
