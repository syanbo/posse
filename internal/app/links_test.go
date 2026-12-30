package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"posse/internal/files"
	"posse/internal/rpc"
)

func TestResolveLinkPath(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	base := filepath.Join(home, "proj")
	os.MkdirAll(filepath.Join(base, "internal/app"), 0o755)
	os.WriteFile(filepath.Join(base, "internal/app/view.go"), nil, 0o644)
	file := filepath.Join(base, "internal/app/view.go")
	for link, want := range map[string]string{
		"internal/app/view.go":            file,
		"internal/app/view.go:42":         file,
		"internal/app/view.go:42:7":       file,
		"internal/app/view.go:42-48":      file,
		"internal/app/view.go:42:7-48:10": file,
		"internal/app/view.go#L42":        file,
		"internal/app/view.go#L42-L48":    file,
		"./internal/app/view.go":          file,
		"../proj/internal/app":            filepath.Join(base, "internal/app"),
		file:                              file,
		"~/proj/internal/app/view.go":     file,
		"~/proj":                          base,
		"internal/app/missing.go":         "",
	} {
		if got, _ := resolveLinkPathLine(link, base); got != want {
			t.Errorf("resolveLinkPathLine(%q) = %q, want %q", link, got, want)
		}
	}
	if got, _ := resolveLinkPathLine("internal/app/view.go", ""); got != "" {
		t.Errorf("relative path without base = %q", got)
	}
}

// file:// 后面直接拼的路径里有 #、? 或单独的 %：url.Parse 截掉或报错时按原文找到文件；百分号编码的照常解码。
func TestFileLinkPath(t *testing.T) {
	dir := t.TempDir()
	a := &app{}
	for _, name := range []string{"a#b.png", "a?b.png", "a b.png", "100%.png", "a%zz#b.png"} {
		file := filepath.Join(dir, name)
		os.WriteFile(file, nil, 0o644)
		links := []string{"file://" + file, "file://localhost" + file}
		if name == "a#b.png" {
			links = append(links, "file://"+dir+"/a%23b.png")
		}
		if name == "a b.png" {
			links = append(links, "file://"+dir+"/a%20b.png")
		}
		for _, link := range links {
			if got, local := a.linkPath(nil, link); got != file || !local {
				t.Errorf("linkPath(%q) = %q %v, want %q", link, got, local, file)
			}
		}
	}
	if got, local := a.linkPath(nil, "file://"+dir+"/gone#x.png"); got != "" || !local {
		t.Errorf("missing file = %q %v", got, local)
	}
}

// 在真的终端里点链接：OSC 8 超链接（Claude 的 [Image #N] 就是这样指向 file:// 的）和打印出来的路径单击弹出链接卡片，
// Cmd+点击直接打开（文件在文件标签里，设置成单击直接打开时反过来）；从链接上拖动是选文字，不打开。网址单击弹出卡片，Cmd+点击在网页标签里打开，Shift+Cmd+点击交给浏览器。
func TestClickOpensLinkCard(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "notes.txt")
	os.WriteFile(file, nil, 0o644)
	sub := filepath.Join(dir, "sub")
	os.Mkdir(sub, 0o755)

	a := previewApp(t)
	v := &termView{id: "t1"}
	var calls []string
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	font := a.termFont()
	padding := terminal.Padding{X: 6, Y: 4}
	term, err := terminal.New(terminal.Options{Conn: nopConn{done}, Font: font, Padding: padding,
		LinkClick: func(link string, mods ui.Modifiers) bool {
			calls = append(calls, link)
			return a.openLink(v, link, mods)
		},
		LinkUsable: func(link string) bool { return a.linkUsable(v, link) }})
	if err != nil {
		t.Skip("terminal unavailable:", err)
	}
	t.Cleanup(func() { term.Close() })
	v.term = term
	a.panes[0] = v
	var feed string
	for range 4 {
		feed += "\x1b]8;;file://" + file + "\x1b\\[Image #1]\x1b]8;;\x1b\\\r\n"
	}
	// 路径后面跟着中文句号，句号不算路径
	for range 4 {
		feed += sub + "。\r\n"
	}
	// 第 8–11 行：指向不存在文件的超链接和路径，不能点
	for range 2 {
		feed += "\x1b]8;;file://" + dir + "/gone.png\x1b\\[Image #2]\x1b]8;;\x1b\\\r\n"
	}
	for range 2 {
		feed += dir + "/gone.txt\r\n"
	}
	// 第 12–13 行：网址
	const site = "https://play.google.com/store/apps/details?id=com.ironhidegames.android.kingdomrush"
	for range 2 {
		feed += site + "\r\n"
	}
	term.Feed([]byte(feed))
	tt := newPreviewTester(a, true)
	bounds, ok := tt.Find("Terminal")
	if !ok {
		t.Fatal("terminal view not found")
	}
	metrics := (ui.Font{Family: font.Family, Size: font.Size, Weight: font.Weight}).Metrics()
	// 预览是 2×，终端把行高向上取整到整像素后再定位格子。
	rowHeight := float32(math.Ceil(float64((metrics.Ascent+metrics.Descent+metrics.LineGap)*2)-0.05)) / 2
	rowY := func(row int) float32 { return bounds.Y + padding.Y + (float32(row)+0.5)*rowHeight }

	// 第 0–3 行是超链接，第 4–7 行是路径
	// 从链接上拖开：选文字，不打开
	tt.MoveTo(ui.Point{X: termX(42), Y: rowY(1)})
	tt.Frame()
	tt.Press(ui.Point{X: termX(42), Y: rowY(1)}, 0)
	tt.Frame()
	tt.MoveTo(ui.Point{X: termX(82), Y: rowY(3)})
	tt.Frame()
	tt.Release(ui.Point{X: termX(82), Y: rowY(3)})
	tt.Frame()
	if a.linkCard != nil {
		t.Fatal("drag from a link opened the card")
	}
	// 悬停时链接下面有下划线
	tt.MoveTo(ui.Point{X: termX(42), Y: rowY(1)})
	tt.Frame()
	tt.Frame()
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "link-hover.png")
	}
	// 原地单击打开
	tt.ClickAt(ui.Point{X: termX(42), Y: rowY(1)})
	tt.Frame()
	tt.Frame()
	if a.linkCard == nil || a.linkCard.path != file || a.linkCard.isDir {
		t.Fatalf("plain click on hyperlink: %+v err=%q calls=%q", a.linkCard, a.err, calls)
	}
	tt.Frame()
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		tt.Advance(time.Second)
		savePNG(t, tt, "link-path-card.png")
	}
	if !a.linkCard.placed {
		t.Fatal("card not placed")
	}
	// 卡片坐标必须跟随被点击的链接，不能因内层终端截断 OnPointerMove 落回左上角 (0, 0)
	if a.linkCard.x < 20 || a.linkCard.y < 10 {
		t.Fatalf("plain click card anchored at top-left (%g, %g), expected near click", a.linkCard.x, a.linkCard.y)
	}
	firstCardY := a.linkCard.y
	// 点卡片外面关掉
	tt.ClickAt(ui.Point{X: 600, Y: 600})
	tt.Frame()
	if a.linkCard != nil {
		t.Fatal("outside click did not close the card")
	}
	// Cmd+点击当前工作区外的目录：文件栏里显示不了，弹卡片
	cmdClick(tt, termX(42), rowY(5))
	if a.linkCard == nil || a.linkCard.path != sub || !a.linkCard.isDir {
		t.Fatalf("Cmd+click on path: %+v", a.linkCard)
	}
	tt.Frame()
	if !a.linkCard.placed || a.linkCard.y <= firstCardY+20 {
		t.Fatalf("row 5 card y = %g (placed=%v), expected clearly below row 1 card y = %g", a.linkCard.y, a.linkCard.placed, firstCardY)
	}
	a.linkCard = nil
	a.markDirty()
	tt.Frame()
	// 设置成单击直接打开：反过来，Cmd+点击弹卡片
	a.state.LinkClickOpens = true
	cmdClick(tt, termX(42), rowY(1))
	if a.linkCard == nil || a.linkCard.path != file {
		t.Fatalf("Cmd+click with LinkClickOpens: %+v", a.linkCard)
	}
	a.linkCard = nil
	a.state.LinkClickOpens = false
	a.markDirty()
	tt.Frame()

	// 不存在的文件：单击和 Cmd+点击都没反应（第 8 行超链接、第 10 行路径）
	calls = nil
	for _, y := range []float32{rowY(8), rowY(10)} {
		tt.ClickAt(ui.Point{X: termX(42), Y: y})
		tt.Frame()
		cmdClick(tt, termX(42), y)
	}
	if a.linkCard != nil || len(calls) != 0 || a.err != "" {
		t.Fatalf("missing files opened: card %+v calls %q err %q", a.linkCard, calls, a.err)
	}

	// 网址：单击弹出卡片、不打开，Cmd+点击直接打开、不弹卡片
	urlY := rowY(12)
	tt.ClickAt(ui.Point{X: termX(42), Y: urlY})
	tt.Frame()
	tt.Frame()
	if a.linkCard == nil || a.linkCard.url != site || len(tt.OpenedURLs()) != 0 {
		t.Fatalf("plain click on URL: %+v opened %q calls %q", a.linkCard, tt.OpenedURLs(), calls)
	}
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		tt.Advance(time.Second)
		savePNG(t, tt, "link-url-card.png")
	}
	a.linkCard = nil
	a.markDirty()
	tt.Frame()
	// 本地网页的卡片：最前面是在网页标签里打开
	page := filepath.Join(dir, "report.html")
	if err := os.WriteFile(page, []byte("<h1>hi</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.openLink(v, page, 0)
	tt.Frame()
	if a.linkCard == nil || a.linkCard.path != page || a.linkCard.ws == nil {
		t.Fatalf("plain click on HTML: card %+v", a.linkCard)
	}
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		tt.Advance(time.Second)
		savePNG(t, tt, "link-html-card.png")
	}
	a.linkCard = nil
	a.markDirty()
	tt.Frame()
	// Shift+Cmd+点击：交给浏览器，不开网页标签
	tt.HoldModifiers(ui.Cmd | ui.Shift)
	tt.MoveTo(ui.Point{X: termX(42), Y: urlY})
	tt.Frame()
	tt.ClickAt(ui.Point{X: termX(42), Y: urlY})
	tt.Frame()
	tt.HoldModifiers(0)
	tt.Frame()
	if a.linkCard != nil || len(tt.OpenedURLs()) != 1 || tt.OpenedURLs()[0] != site || a.files[a.selected] != nil && len(a.files[a.selected].docs) != 0 {
		t.Fatalf("Shift+Cmd+click on URL: card %+v opened %q", a.linkCard, tt.OpenedURLs())
	}
	// Cmd+点击：在网页标签里打开
	cmdClick(tt, termX(42), urlY)
	fv := a.files[a.selected]
	if a.linkCard != nil || len(tt.OpenedURLs()) != 1 || fv == nil || fv.cur == nil || fv.cur.web == nil || fv.cur.web.url != site {
		t.Fatalf("Cmd+click on URL: card %+v opened %q files %+v", a.linkCard, tt.OpenedURLs(), fv)
	}

	// 直接打开文件：Cmd+点击，或设置成单击直接打开时的单击，在文件标签里打开、跳到 :行
	// 设置互换时 Shift+Cmd+点击在 Posse 里打开
	for _, c := range []struct {
		opens, swap bool
		mods        ui.Modifiers
	}{{false, false, ui.Cmd}, {true, false, 0}, {false, true, ui.Cmd | ui.Shift}, {true, true, ui.Cmd | ui.Shift}} {
		a.state.LinkClickOpens, a.state.LinkSwapSystem = c.opens, c.swap
		delete(a.files, a.selected)
		a.openLink(v, file+":1", c.mods)
		if fv := a.files[a.selected]; a.linkCard != nil || fv == nil || fv.cur == nil || fv.cur.path != file {
			t.Fatalf("open file directly (LinkClickOpens=%v LinkSwapSystem=%v): card %+v files %+v", c.opens, c.swap, a.linkCard, fv)
		}
	}
	a.state.LinkClickOpens, a.state.LinkSwapSystem = false, false
	// 本地网页直接打开的是网页标签，源码从卡片的「在文件标签中打开」看
	delete(a.files, a.selected)
	a.openLink(v, page, ui.Cmd)
	if fv := a.files[a.selected]; a.linkCard != nil || fv == nil || fv.cur == nil || fv.cur.web == nil || fv.cur.web.url != fileURL(page) {
		t.Fatalf("open HTML directly: card %+v files %+v", a.linkCard, fv)
	}
	// 没有工作区能放这个文件：弹卡片，不是点了没反应
	sel := a.selected
	a.selected = "gone"
	a.openLink(&termView{id: "gone"}, file, ui.Cmd)
	if a.linkCard == nil || a.linkCard.path != file {
		t.Fatalf("open file with no workspace: card %+v", a.linkCard)
	}
	a.selected, a.linkCard = sel, nil
}

func TestLinkLine(t *testing.T) {
	for link, want := range map[string]int{
		"/tmp/a.go:12":                   12,
		"a.go:3:4":                       3,
		"a.go:305-307":                   305,
		"a.go:305:4-307:8":               305,
		"a.go#L305":                      305,
		"a.go#L305-L307":                 305,
		"/tmp/a.go":                      0,
		"file:///tmp/log:2024":           0,
		"file:///tmp/a#L10.png":          0,
		"file:///tmp/a.go#L305":          305,
		"file:///tmp/a.go#L305-L307":     305,
		"file:///tmp/a.go#L305-307":      305,
		"file:///tmp/a.go#L305C4-L307C9": 305,
	} {
		if got := linkLine(link); got != want {
			t.Errorf("linkLine(%q) = %d, want %d", link, got, want)
		}
	}
}

func TestClickFileLinkJumpsToLine(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "mobile.go")
	if err := os.WriteFile(file, []byte("1\n2\n3\n4\n5 target\n6\n7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	literalHash := filepath.Join(dir, "foo#L5")
	if err := os.WriteFile(literalHash, []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := previewApp(t)
	v := &termView{id: "t1"}

	// file:// 带 #L5-L7：弹出卡片带行号并在「在文件标签中打开」时跳到第 5 行
	a.openLink(v, "file://"+file+"#L5-L7", 0)
	if a.linkCard == nil || a.linkCard.path != file || a.linkCard.line != 5 {
		t.Fatalf("file://#L5-L7 card = %+v", a.linkCard)
	}
	if !a.openLinkFile(a.linkCard) {
		t.Fatal("openLinkFile failed")
	}
	if fv := a.files[a.selected]; fv == nil || fv.cur == nil || fv.cur.path != file || fv.cur.gotoLine != 5 {
		t.Fatalf("openLinkFile doc = %+v", fv)
	}

	// 普通路径带 :5-7 直接 Cmd+点击打开也跳到第 5 行
	delete(a.files, a.selected)
	a.linkCard = nil
	a.openLink(v, file+":5-7", ui.Cmd)
	if fv := a.files[a.selected]; a.linkCard != nil || fv == nil || fv.cur == nil || fv.cur.gotoLine != 5 {
		t.Fatalf("Cmd+click path:5-7 card=%+v files=%+v", a.linkCard, fv)
	}

	// 磁盘文件名本身含 #L5 时不当作行号锚点
	a.linkCard = nil
	a.openLink(v, "file://"+literalHash, 0)
	if a.linkCard == nil || a.linkCard.path != literalHash || a.linkCard.line != 0 {
		t.Fatalf("literal #L5 file card = %+v", a.linkCard)
	}

	// 同目录存在真实文件名 mobile.go#L5 和 mobile.go:5-7 时，纯文本路径优先打开真实文件而非截断到 mobile.go:5
	for _, name := range []string{"mobile.go#L5", "mobile.go:5-7"} {
		exact := filepath.Join(dir, name)
		if err := os.WriteFile(exact, []byte("exact\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		a.linkCard = nil
		a.openLink(v, exact, 0)
		if a.linkCard == nil || a.linkCard.path != exact || a.linkCard.line != 0 {
			t.Fatalf("literal plain path %q card = %+v, want exact file with line 0", exact, a.linkCard)
		}
	}

	// 标准 file:// URI 路径含百分号编码井号（%23）且带独立 #L5-L7 锚点：保留真实文件并跳到第 5 行
	hashName := filepath.Join(dir, "foo#bar.go")
	if err := os.WriteFile(hashName, []byte("1\n2\n3\n4\n5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	encodedURI := "file://" + filepath.Join(dir, "foo%23bar.go") + "#L5-L7"
	a.linkCard = nil
	a.openLink(v, encodedURI, 0)
	if a.linkCard == nil || a.linkCard.path != hashName || a.linkCard.line != 5 {
		t.Fatalf("encoded hash URI card = %+v, want %q line 5", a.linkCard, hashName)
	}
	delete(a.files, a.selected)
	a.openPreviewLink(a.selected, encodedURI)
	if fv := a.files[a.selected]; fv == nil || fv.cur == nil || fv.cur.path != hashName || fv.cur.gotoLine != 5 {
		t.Fatalf("openPreviewLink encoded hash URI doc = %+v", fv)
	}
}

// 远端工作区同时存在 source.go#L5 和 source.go 时，先经目标 files.stat 核对完整文件名，避免误截断打开另一文件。
func TestRemotePlainLinkChecksExactTargetFile(t *testing.T) {
	a, f := requestTestApp(t, "remote")
	const repo = "/remote/repo"
	a.files = map[string]*filesView{}
	a.activeTerm = map[string]string{"w1": "t1"}
	a.workspaces = []workspace{{ID: "w1", Path: repo, Terminals: []terminalInfo{{ID: "t1", Dir: repo}}}}
	a.indexWorkspaces()
	a.selected = "w1"
	v := &termView{id: "t1", dir: repo}

	existing := map[string]files.Stamp{
		repo + "/source.go":    {Size: 16, Ino: 1, Mode: 0o600},
		repo + "/source.go#L5": {Size: 22, Ino: 2, Mode: 0o600},
	}
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
		if p.Method != "files.stat" {
			return nil, rpc.Errorf(rpc.CodeUnknown, "unexpected %s", p.Method)
		}
		var args rpc.FilePathsParams
		if err := json.Unmarshal(p.Params, &args); err != nil {
			return nil, err
		}
		out := make([]rpc.FileStatResult, len(args.Paths))
		for i, path := range args.Paths {
			if st, ok := existing[path]; ok {
				out[i] = rpc.FileStatResult{Path: path, Stamp: st}
			} else {
				out[i] = rpc.FileStatResult{Path: path, Stamp: files.Stamp{Missing: true}}
			}
		}
		return out, nil
	}
	f.mu.Unlock()

	// 1. 目标存在真实文件 source.go#L5：单击卡片与 Cmd+点击都保留原名、行号为 0
	if !a.openLink(v, "source.go#L5", 0) {
		t.Fatal("openLink(source.go#L5) returned false")
	}
	waitUntil(t, a, func() bool { return a.linkCard != nil }, "remote link card did not open")
	if a.linkCard == nil || a.linkCard.path != repo+"/source.go#L5" || a.linkCard.line != 0 {
		t.Fatalf("remote literal #L5 card = %+v", a.linkCard)
	}

	a.linkCard = nil
	delete(a.files, "w1")
	if !a.openLink(v, "source.go#L5", ui.Cmd) {
		t.Fatal("Cmd+click openLink(source.go#L5) returned false")
	}
	waitUntil(t, a, func() bool {
		fv := a.files["w1"]
		return fv != nil && fv.cur != nil
	}, "remote link did not open a document")
	if fv := a.files["w1"]; fv == nil || fv.cur == nil || fv.cur.path != repo+"/source.go#L5" || fv.cur.gotoLine != 0 {
		t.Fatalf("remote literal #L5 doc = %+v", fv)
	}

	// 2. 目标不存在 source.go#L3-L6，但存在 source.go：剥离后缀并跳到第 3 行
	a.linkCard = nil
	delete(a.files, "w1")
	if !a.openLink(v, "source.go#L3-L6", ui.Cmd) {
		t.Fatal("Cmd+click openLink(source.go#L3-L6) returned false")
	}
	waitUntil(t, a, func() bool {
		fv := a.files["w1"]
		return fv != nil && fv.cur != nil
	}, "remote link did not open a document")
	if fv := a.files["w1"]; fv == nil || fv.cur == nil || fv.cur.path != repo+"/source.go" || fv.cur.gotoLine != 3 {
		t.Fatalf("remote line range doc = %+v", fv)
	}

	// 3. 目标不存在 source.go:5-7，但存在 source.go：剥离后缀并跳到第 5 行
	a.linkCard = nil
	delete(a.files, "w1")
	if !a.openLink(v, "source.go:5-7", 0) {
		t.Fatal("openLink(source.go:5-7) returned false")
	}
	waitUntil(t, a, func() bool { return a.linkCard != nil }, "remote link card did not open")
	if a.linkCard == nil || a.linkCard.path != repo+"/source.go" || a.linkCard.line != 5 {
		t.Fatalf("remote :5-7 card = %+v", a.linkCard)
	}

	// 4. 目标查询完整路径权限拒绝 / 整批 RPC 失败 / 两项都缺失：不静默回退到另一文件
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
		var args rpc.FilePathsParams
		_ = json.Unmarshal(p.Params, &args)
		return []rpc.FileStatResult{
			{Path: args.Paths[0], Error: rpc.Errorf(rpc.CodePermissionDenied, "permission denied")},
			{Path: args.Paths[1], Stamp: existing[repo+"/source.go"]},
		}, nil
	}
	f.mu.Unlock()
	a.linkCard, a.err = nil, ""
	a.openLink(v, "source.go#L5", 0)
	waitFileUpdate(t, a)
	a.runPending()
	if a.linkCard != nil || a.err == "" {
		t.Fatalf("permission error should report error and not open stripped file: card=%+v err=%q", a.linkCard, a.err)
	}

	f.mu.Lock()
	f.desktopCall = func(_ context.Context, _ rpc.DesktopCall) (any, error) {
		return nil, rpc.Errorf(rpc.CodeInternal, "stat failed")
	}
	f.mu.Unlock()
	a.linkCard, a.err = nil, ""
	a.openLink(v, "source.go#L5", 0)
	waitFileUpdate(t, a)
	a.runPending()
	if a.linkCard != nil || a.err == "" {
		t.Fatalf("batch stat error should report error and not open stripped file: card=%+v err=%q", a.linkCard, a.err)
	}

	f.mu.Lock()
	f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
		var args rpc.FilePathsParams
		_ = json.Unmarshal(p.Params, &args)
		return []rpc.FileStatResult{
			{Path: args.Paths[0], Stamp: files.Stamp{Missing: true}},
			{Path: args.Paths[1], Stamp: files.Stamp{Missing: true}},
		}, nil
	}
	f.mu.Unlock()
	a.linkCard, a.err = nil, ""
	a.openLink(v, "missing.go:5", 0)
	waitFileUpdate(t, a)
	a.runPending()
	if a.linkCard != nil || a.err != "" {
		t.Fatalf("both missing should stay silent with no card: card=%+v err=%q", a.linkCard, a.err)
	}

	// 5. 同一主机上较早的慢查询晚于后续点击返回时，不能覆盖较新的链接卡片
	started := make(chan struct{})
	release := make(chan struct{})
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
		close(started)
		<-release
		var args rpc.FilePathsParams
		_ = json.Unmarshal(p.Params, &args)
		return []rpc.FileStatResult{
			{Path: args.Paths[0], Stamp: files.Stamp{Missing: true}},
			{Path: args.Paths[1], Stamp: existing[repo+"/source.go"]},
		}, nil
	}
	f.mu.Unlock()
	a.linkCard, a.err = nil, ""
	a.openLink(v, "first.go:5", 0)
	<-started
	a.openLink(v, "second.go", 0)
	if a.linkCard == nil || a.linkCard.path != repo+"/second.go" {
		t.Fatalf("second click card = %+v", a.linkCard)
	}
	close(release)
	waitFileUpdate(t, a)
	a.runPending()
	if a.linkCard == nil || a.linkCard.path != repo+"/second.go" {
		t.Fatalf("stale slow click overwrote newer card: %+v", a.linkCard)
	}
}

// 程序开着鼠标跟踪（Claude、Codex 都开）时，从链接上拖开照样选文字，程序收不到这次按下、移动和松开；原地单击仍打开链接。
func TestDragFromLinkWithMouseTracking(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "notes.txt")
	os.WriteFile(file, nil, 0o644)

	a := previewApp(t)
	v := &termView{id: "t1"}
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	conn := &recordConn{nopConn: nopConn{done}}
	var opened []string
	term, err := terminal.New(terminal.Options{Conn: conn, Font: a.termFont(),
		OpenLink:   func(link string) bool { opened = append(opened, link); return true },
		LinkUsable: func(link string) bool { return a.linkUsable(v, link) }})
	if err != nil {
		t.Skip("terminal unavailable:", err)
	}
	t.Cleanup(func() { term.Close() })
	v.term = term
	a.panes[0] = v
	feed := "\x1b[?1000h\x1b[?1006h"
	for range 4 {
		feed += "\x1b]8;;file://" + file + "\x1b\\[Image #1]\x1b]8;;\x1b\\\r\n"
	}
	term.Feed([]byte(feed))
	tt := newPreviewTester(a, true)

	tt.MoveTo(ui.Point{X: termX(42), Y: 80})
	tt.Frame()
	tt.Press(ui.Point{X: termX(42), Y: 80}, 0)
	tt.Frame()
	tt.MoveTo(ui.Point{X: termX(92), Y: 120})
	tt.Frame()
	tt.Release(ui.Point{X: termX(92), Y: 120})
	tt.Frame()
	if len(opened) != 0 {
		t.Fatalf("drag from a link opened it: %q", opened)
	}
	if sel := term.Selection(); !strings.Contains(sel, "Image #1") {
		t.Fatalf("drag from a link selected %q", sel)
	}
	if w := conn.written(); strings.Contains(w, "\x1b[<") {
		t.Fatalf("program got mouse reports %q", w)
	}

	tt.MoveTo(ui.Point{X: termX(42), Y: 80})
	tt.Frame()
	tt.ClickAt(ui.Point{X: termX(42), Y: 80})
	tt.Frame()
	if len(opened) != 1 || term.Selection() != "" {
		t.Fatalf("click on a link: opened %q selection %q", opened, term.Selection())
	}
	if w := conn.written(); strings.Contains(w, "\x1b[<") {
		t.Fatalf("program got mouse reports %q", w)
	}
}

// recordConn 记下终端写给程序的输入。
type recordConn struct {
	nopConn
	mu  sync.Mutex
	out []byte
}

func (c *recordConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.out = append(c.out, p...)
	return len(p), nil
}

func (c *recordConn) written() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return string(c.out)
}

// cmdClick 按住 Cmd 移到 (x, y) 再点，像用户那样：终端按指针下的格子和修饰键判断是不是在点链接。
func cmdClick(tt *ui.Tester, x, y float32) {
	tt.HoldModifiers(ui.Cmd)
	tt.MoveTo(ui.Point{X: x, Y: y})
	tt.Frame()
	tt.ClickAt(ui.Point{X: x, Y: y})
	tt.Frame()
	tt.HoldModifiers(0)
	tt.Frame()
}

// 点在终端下半部分时卡片往上弹，卡片的下边紧挨着点击处，矮的（文件夹）高的（图片）都一样；上半部分往下弹。
func TestLinkCardPlacement(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name    string
		y       float32
		preview bool
	}{
		{"folder low", 560, false},
		{"image low", 560, true},
		{"folder high", 100, false},
		{"tall image low", 560, true},
		{"tall image middle", 330, true},
	} {
		a := previewApp(t)
		card := &linkCard{path: dir, isDir: !tc.preview, x: 200, y: tc.y, placed: true}
		if tc.preview {
			w, h := 640, 400
			if strings.HasPrefix(tc.name, "tall") {
				w, h = 600, 1300 // 手机截图
			}
			card.preview = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, w, h)))
		}
		a.linkCard = card
		tt := newPreviewTester(a, true)
		tt.Frame()
		tt.Frame() // 第二帧按量出的卡片高度压图片
		// 最后一行：文件夹是"在访达中打开"，文件是"在访达中显示"
		last := "在访达中打开"
		if !card.isDir {
			last = "在访达中显示"
		}
		r, ok := tt.Find(last)
		if !ok {
			t.Fatalf("%s: card missing", tc.name)
		}
		top, ok := tt.Find(shortPath(dir))
		if !ok {
			t.Fatalf("%s: path missing", tc.name)
		}
		// 终端区域从窗口 y≈40 开始；卡片的 card.y 相对终端区域
		click := 40 + tc.y
		// 整张卡片都在终端区域里（窗口 760 高，底下是状态栏）
		if top.Y < 40 || r.Y+r.H > 730 {
			t.Errorf("%s: card spans %.0f..%.0f, outside the terminal", tc.name, top.Y, r.Y+r.H)
		}
		if tc.name == "tall image middle" {
			continue
		}
		if tc.y > 300 {
			if bottom := r.Y + r.H; bottom > click || click-bottom > 40 {
				t.Errorf("%s: card bottom %.0f, click at %.0f", tc.name, bottom, click)
			}
		} else if top.Y < click || top.Y-click > 40 {
			t.Errorf("%s: card top %.0f, click at %.0f", tc.name, top.Y, click)
		}
	}
}

// 悬停预览放进终端区域、不盖住指针；竖图放在指针旁边，比只放上下大。
func TestPlaceHoverPreview(t *testing.T) {
	const bw, bh = 1000, 800
	for _, tc := range []struct {
		name         string
		x, y, iw, ih float32
		side         bool // 应该在指针左右
	}{
		{"wide top", 300, 100, 1600, 900, false},
		{"wide bottom", 300, 700, 1600, 900, false},
		{"phone middle", 300, 400, 1179, 2556, true},
		{"phone right edge", 950, 300, 1179, 2556, true},
		{"long screenshot", 300, 400, 1000, 20000, true},
		{"phone near top", 500, 30, 1179, 2556, false},
	} {
		l := placeHoverPreview(bw, bh, tc.x, tc.y, tc.iw, tc.ih, 0)
		r := l.rect
		if r.X < 8 || r.Y < 8 || r.X+r.W > bw-8 || r.Y+r.H > bh-8 {
			t.Errorf("%s: %+v outside area", tc.name, r)
		}
		if r.H > bh*hoverPreviewMaxHeightRatio+0.5 {
			t.Errorf("%s: height %v exceeds 80%% of %v", tc.name, r.H, bh)
		}
		if tc.x >= r.X && tc.x <= r.X+r.W && tc.y >= r.Y && tc.y <= r.Y+r.H {
			t.Errorf("%s: %+v covers pointer", tc.name, r)
		}
		iw, ih := l.imgW, r.H-2*hoverPreviewPad
		if d := iw/ih - tc.iw/tc.ih; d > 0.01 || d < -0.01 {
			t.Errorf("%s: aspect %v, want %v", tc.name, iw/ih, tc.iw/tc.ih)
		}
		if side := tc.y >= r.Y && tc.y <= r.Y+r.H; side != tc.side {
			t.Errorf("%s: %+v side=%v", tc.name, r, side)
		}
	}
	// 竖图按终端高度 80% 封顶（不再占满 100% 终端高度）
	if l := placeHoverPreview(bw, bh, 300, 400, 1179, 2556, 0); math.Abs(float64(l.rect.H-bh*hoverPreviewMaxHeightRatio)) > 1 {
		t.Errorf("phone preview height = %v, want ~%v (80%% of %v)", l.rect.H, bh*hoverPreviewMaxHeightRatio, bh)
	}
	// 4000×4000 大图在普通/大窗下不再被 bw/2 或 800pt 压小，按 2 倍图折算并受视口高 80% 约束，最大不超过 2000×2000pt
	if l := placeHoverPreview(1200, 900, 200, 450, 4000, 4000, hoverPreviewMeta); l.imgW < 680 || math.Abs(float64(l.rect.H-900*hoverPreviewMaxHeightRatio)) > 1 {
		t.Errorf("4000x4000 preview in 1200x900 = %+v, want ~688px image and 720px card height", l)
	}
	if l := placeHoverPreview(2600, 1400, 300, 500, 4000, 4000, hoverPreviewMeta); l.imgW < 1080 || math.Abs(float64(l.rect.H-1400*hoverPreviewMaxHeightRatio)) > 1 {
		t.Errorf("4000x4000 preview in 2600x1400 = %+v, want ~1088px image and 1120px card height", l)
	}
	if l := placeHoverPreview(3000, 2800, 200, 500, 6000, 6000, 0); l.imgW > hoverPreviewMaxDim+0.5 || l.imgH > hoverPreviewMaxDim+0.5 || l.imgW < hoverPreviewMaxDim-0.5 {
		t.Errorf("6000x6000 preview in 3000x2800 = %+v, want capped at 2000x2000", l)
	}
	// 窄终端仍完全留在终端区域内
	if l := placeHoverPreview(600, 800, 100, 100, 1600, 900, 0); l.rect.W > 600-16+0.5 {
		t.Errorf("preview in a narrow terminal is %v wide", l.rect.W)
	}
	// 按 2 倍图（@2x）折算上限：750×200 预览图片宽度不超过 375pt，小图 200×200 不超过 100pt
	if l := placeHoverPreview(2000, 1000, 500, 300, 750, 200, hoverPreviewMeta); l.imgW < 374.5 || l.imgW > 375.5 {
		t.Errorf("750x200 image preview imgW = %v, want 375", l.imgW)
	}
	if l := placeHoverPreview(2000, 1000, 500, 300, 200, 200, 0); l.imgW < 99.5 || l.imgW > 100.5 || l.rect.W > 100+2*hoverPreviewPad+0.5 {
		t.Errorf("200x200 small image blown up: %+v", l)
	}
	// 超小图带底栏元信息时：图片本身严格保持原图宽度一半不放大，外框保留最小可读宽度且不盖住指针
	tiny := placeHoverPreview(2000, 1000, 500, 300, 120, 120, hoverPreviewMeta)
	if tiny.imgW < 59.5 || tiny.imgW > 60.5 {
		t.Fatalf("120x120 image preview imgW = %v, want 60", tiny.imgW)
	}
	if wantW := float32(imagePreviewMetaW + 2*hoverPreviewPad); tiny.rect.W < wantW-0.5 || tiny.rect.W > wantW+0.5 {
		t.Fatalf("120x120 captioned card width = %v, want %v", tiny.rect.W, wantW)
	}
	if x, y := float32(500), float32(300); x >= tiny.rect.X && x <= tiny.rect.X+tiny.rect.W && y >= tiny.rect.Y && y <= tiny.rect.Y+tiny.rect.H {
		t.Fatalf("120x120 captioned preview covers pointer: %+v", tiny.rect)
	}
	// 尺寸行加在图下面，图的比例不变，也不盖住指针
	base := placeHoverPreview(bw, bh, 300, 100, 1600, 900, 0)
	with := placeHoverPreview(bw, bh, 300, 100, 1600, 900, hoverPreviewMeta)
	if with.rect.H < base.rect.H+hoverPreviewMeta-1 || with.rect.X < 8 || with.rect.Y < 8 || with.rect.X+with.rect.W > bw-8 || with.rect.Y+with.rect.H > bh-8 {
		t.Fatalf("captioned preview %+v, plain %+v", with.rect, base.rect)
	}
	if x, y := float32(300), float32(100); x >= with.rect.X && x <= with.rect.X+with.rect.W && y >= with.rect.Y && y <= with.rect.Y+with.rect.H {
		t.Fatalf("captioned preview covers pointer: %+v", with.rect)
	}
	iw, ih := with.imgW, with.rect.H-2*hoverPreviewPad-hoverPreviewMeta
	if d := iw/ih - 1600.0/900; d > 0.02 || d < -0.02 {
		t.Fatalf("caption changed the picture aspect: %v", iw/ih)
	}
	if math.Abs(float64(with.imgH-ih)) > 0.5 {
		t.Fatalf("imgH = %v, want %v", with.imgH, ih)
	}
}

// 终端悬停高图（如手机竖屏截图 922×2000）时，ui.Image 显式按缩放高度布局，不能沿用位图原始像素高度把预览框撑出视口并留下大片空白。
func TestHoverPreviewViewRespectsFittedHeight(t *testing.T) {
	a := previewApp(t)
	bm := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 922, 2000)))
	const path = "/tmp/tall-phone.png"
	a.hoverImage = path
	a.hoverTerm = "t1"
	a.previews = map[string]ui.ImageSource{path: bm}
	a.hoverInfo = map[string]imageInfo{path: {w: 1179, h: 2556, format: "png", bytes: 420 * 1024}}

	tt := newTester(func() {
		area := ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill))
		area.Children(func() {
			ui.DynamicOn(a.sigs.hoverPreviewSig().Get, func(uint64) {
				a.hoverPreviewView(area, "t1")
			})
		})
	}, 1000, 800)
	tt.Frame()
	tt.MoveTo(ui.Point{X: 200, Y: 400})
	a.markHoverPreviewDirty()
	tt.Frame()

	meta := imageMetaText(a.hoverInfo[path])
	r, ok := tt.Find(meta)
	if !ok {
		t.Fatalf("hover preview missing meta text %q; texts=%v", meta, tt.Texts())
	}
	if r.Y <= 0 || r.Y+r.H > 800 {
		t.Fatalf("hover preview meta overflowed viewport (raw bitmap height leaked): meta rect=%+v", r)
	}
}

func TestImageFileInfo(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 30, 20))); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "pic.png")
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	info := imageFileInfo(path)
	if info.w != 30 || info.h != 20 || info.format != "png" || info.bytes != int64(b.Len()) {
		t.Fatalf("info %+v, file %d bytes", info, b.Len())
	}
	if got := imageMetaText(info); got != fmt.Sprintf("30 × 20  PNG  %s", byteSize(b.Len())) {
		t.Fatalf("meta %q", got)
	}
}

// 路径后面紧跟全角标点和中文（中间没有空格）时，标点和后面的字不算路径，链接照样能用。
func TestPathBeforeFullWidthPunct(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.md")
	os.WriteFile(file, nil, 0o644)

	a := previewApp(t)
	v := &termView{id: "t1"}
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	var hovered []string
	term, err := terminal.New(terminal.Options{Conn: nopConn{done}, Font: a.termFont(),
		LinkClick:   func(link string, mods ui.Modifiers) bool { return a.openLink(v, link, mods) },
		LinkUsable:  func(link string) bool { return a.linkUsable(v, link) },
		OnHoverLink: func(link string) { hovered = append(hovered, link) }})
	if err != nil {
		t.Skip("terminal unavailable:", err)
	}
	t.Cleanup(func() { term.Close() })
	v.term = term
	a.panes[0] = v
	// 路径照 Claude Code 的代码片段带颜色，悬停的下划线跟文字同色
	term.Feed([]byte("见 (\x1b[38;2;177;185;249m" + file + ")\x1b[39m，去掉右括号后展开\r\n"))
	tt := newPreviewTester(a, true)
	for x := float32(250); x < 1100; x += 6 {
		tt.MoveTo(ui.Point{X: x, Y: 51})
		tt.Frame()
	}
	if len(hovered) == 0 || hovered[0] != file {
		t.Fatalf("hovered %q, want %q", hovered, file)
	}
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		tt.MoveTo(ui.Point{X: 400, Y: 51})
		tt.Frame()
		tt.Frame()
		savePNG(t, tt, "link-hover-color.png")
	}
}

func TestWebAddress(t *testing.T) {
	for in, want := range map[string]string{
		"https://example.com/a": "https://example.com/a",
		"example.com/a?b=1":     "https://example.com/a?b=1",
		"localhost:3000":        "http://localhost:3000",
		"127.0.0.1:8080/x":      "http://127.0.0.1:8080/x",
		"192.168.1.5:3000":      "http://192.168.1.5:3000",
		"0.0.0.0:8080":          "http://0.0.0.0:8080",
		"myhost.local:5173":     "http://myhost.local:5173",
		"[::1]:3000":            "http://[::1]:3000",
		"localhost.evil.com":    "https://localhost.evil.com",
		"  go.dev  ":            "https://go.dev",
		"hello":                 "",
		"two words.com":         "",
		"ftp://example.com":     "",
		"":                      "",
		"/tmp/a b/r.html":       "file:///tmp/a%20b/r.html",
		"/tmp/x/../r.html":      "file:///tmp/r.html",
		"file:///tmp/r.html":    "file:///tmp/r.html",
	} {
		if got := webAddress(in); got != want {
			t.Errorf("webAddress(%q) = %q, want %q", in, got, want)
		}
	}
}

// termX 是主区域里离侧栏右边 dx 的横坐标（默认宽的侧栏），终端、标签栏的坐标都按它算，侧栏宽度变了不用改测试。
func termX(dx float32) float32 { return navigationWidth() + sidebarDefault() + dx }

// 链接指向别的工作区里的文件时，在链接所在终端的工作区里打开，不切走。
func TestOpenLinkFileStaysInWorkspace(t *testing.T) {
	here, there := t.TempDir(), t.TempDir()
	file := filepath.Join(there, "report.md")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	a := &app{activeTerm: map[string]string{}, selected: "w1", workspaces: []workspace{
		{ID: "w1", Path: here, Terminals: []terminalInfo{{ID: "t1"}}},
		{ID: "w2", Path: there},
	}}
	// 卡片记的是旧的一份工作区：按 ID 现查
	stale := *a.workspace("w1")
	if !a.openLinkFile(&linkCard{path: file, ws: &stale}) {
		t.Fatal("not opened")
	}
	if a.selected != "w1" || a.activeTerm["w1"] != filesTabID {
		t.Fatalf("selected %q, active tab %q", a.selected, a.activeTerm["w1"])
	}
	if v := a.files["w1"]; v == nil || v.cur == nil || v.cur.path != file {
		t.Fatal("file not current in w1's files tab")
	}
	if a.files["w2"] != nil {
		t.Fatal("opened in the file's own workspace")
	}
	// 工作区已经不在了：不打开
	a.workspaces = a.workspaces[1:]
	if a.openLinkFile(&linkCard{path: file, ws: &stale}) {
		t.Fatal("opened in a removed workspace")
	}
}

// 别的工作区里的文件没有相对这个工作区的路径：复制相对路径、跳到定义都不用 ../.. 的路径。
func TestRelInside(t *testing.T) {
	for _, tc := range []struct {
		path string
		rel  string
		ok   bool
	}{
		{"/p/main/a/b.go", "a/b.go", true},
		{"/p/main", ".", true},
		{"/p/wt/a.go", "", false},
		{"/p/main..x/a.go", "", false},
		{"/p", "", false},
	} {
		if rel, ok := relInside("/p/main", tc.path); rel != tc.rel || ok != tc.ok {
			t.Errorf("%s: %q %v, want %q %v", tc.path, rel, ok, tc.rel, tc.ok)
		}
	}
}

// 链接卡片开着时终端里按 Esc 关掉卡片、不交给程序；别的分栏的卡片不管。
func TestEscClosesLinkCard(t *testing.T) {
	a := previewApp(t)
	a.linkCard = &linkCard{path: "/x.png", term: "t2"}
	if a.termKey(&termView{}, "t1", 0, ui.KeyEscape) || a.linkCard == nil {
		t.Fatal("Esc in another pane closed the card")
	}
	if !a.termKey(&termView{}, "t2", 0, ui.KeyEscape) || a.linkCard != nil {
		t.Fatal("Esc did not close the card")
	}
	if a.termKey(&termView{}, "t2", 0, ui.KeyEscape) {
		t.Fatal("Esc without a card was taken")
	}
}

// Claude 输入框里还没发送的 [Image #N] 指向会话图片目录里的 N.png；别的 agent、别的终端、还没存下的都不算链接。
func TestPastedImageTag(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	sid := "posse-test-" + filepath.Base(tmp)
	dir := filepath.Join(tmp, fmt.Sprintf("claude-%d", os.Getuid()), "-proj", sid, "images")
	os.MkdirAll(dir, 0o755)
	img := filepath.Join(dir, "2.png")
	os.WriteFile(img, []byte("x"), 0o644)

	a := previewApp(t)
	a.workspaces[0].Terminals = append(a.workspaces[0].Terminals,
		terminalInfo{ID: "tc", Agent: "claude", AgentState: &agentState{SessionID: sid}},
		terminalInfo{ID: "tx", Agent: "codex", AgentState: &agentState{SessionID: sid}})
	claude, codex := &termView{id: "tc"}, &termView{id: "tx"}
	if p, local := a.linkPath(claude, "[Image #2]"); p != img || !local {
		t.Fatalf("[Image #2] = %q, want %q", p, img)
	}
	if !a.linkUsable(claude, "[Image #2]") {
		t.Fatal("[Image #2] not usable")
	}
	if a.linkUsable(claude, "[Image #3]") {
		t.Fatal("[Image #3] usable before Claude saved it")
	}
	if a.linkUsable(codex, "[Image #2]") {
		t.Fatal("[Image #2] in a codex terminal usable")
	}
}

// 网址卡片开着时它的工作区被删了：不再给出「在 Posse 中打开」（会给不存在的工作区建网页标签）。
func TestURLCardWorkspaceGone(t *testing.T) {
	a := previewApp(t)
	stale := a.workspaces[0]
	stale.ID = "w-deleted"
	a.linkCard = &linkCard{url: "https://example.com", ws: &stale, x: 200, y: 200, placed: true}
	tt := newPreviewTester(a, true)
	tt.Frame()
	tt.Frame()
	if tt.HasText("在 Posse 中打开") {
		t.Fatal("offered to open in a deleted workspace")
	}
	live := a.workspaces[0]
	a.linkCard = &linkCard{url: "https://example.com", ws: &live, x: 200, y: 200, placed: true}
	a.markDirty()
	tt.Frame()
	tt.Frame()
	if !tt.HasText("在 Posse 中打开") {
		t.Fatal("live workspace lost the web tab item")
	}
}

func TestLongURLCard(t *testing.T) {
	a := previewApp(t)
	link := "https://example.com/oauth/authorize?response_type=code&state=" + strings.Repeat("aB0123456789", 48) + "&scope=openid"
	openCard := func() {
		a.linkCard = &linkCard{url: link, ws: &a.workspaces[0], x: 200, y: 120, placed: true}
		a.markDirty()
	}
	openCard()
	tt := newPreviewTester(a, true)
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "link-long-url-card.png")
	}
	heading, headingOK := tt.Find(link)
	copyButton, copyOK := tt.Find("复制链接")
	const browserLabel = "在浏览器中打开"
	browserRow, browserOK := tt.Find(browserLabel)
	if !headingOK || !copyOK || !browserOK {
		t.Fatal("URL card is missing its heading or actions")
	}
	if heading.X < browserRow.X || heading.X+heading.W > copyButton.X || copyButton.X+copyButton.W > browserRow.X+browserRow.W {
		t.Fatalf("URL card header overflows: text %v, copy button %v, browser row %v", heading, copyButton, browserRow)
	}
	if err := tt.Click("复制链接"); err != nil {
		t.Fatal(err)
	}
	if tt.Clipboard() != link {
		t.Fatal("copy did not use the full URL")
	}
	openCard()
	tt.Frame()
	if err := tt.Click(browserLabel); err != nil {
		t.Fatal(err)
	}
	if urls := tt.OpenedURLs(); len(urls) != 1 || urls[0] != link {
		t.Fatalf("browser did not receive the full URL: %q", urls)
	}
}
