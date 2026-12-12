package app

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/rpc"
)

func TestDesktopWebUAAndDeviceSwitch(t *testing.T) {
	ua := buildDesktopWebUA("18.4")
	if !strings.Contains(ua, "Version/18.4") {
		t.Fatalf("desktop UA missing Version: %q", ua)
	}
	if strings.Count(ua, "Safari/") != 1 {
		t.Fatalf("desktop UA Safari count = %d in %q, want 1", strings.Count(ua, "Safari/"), ua)
	}
	// 关闭手机预览时应回到带 Safari/ 的桌面 UA，不再退回空串。
	got := devUA("")
	if !strings.Contains(got, "Version/") || strings.Count(got, "Safari/") != 1 {
		t.Fatalf("devUA(\"\") = %q, want standard desktop Safari UA", got)
	}
	for _, id := range []string{"iphone", "se", "pixel", "ipad"} {
		m := devUA(id)
		if strings.Count(m, "Safari/") != 1 {
			t.Fatalf("devUA(%q) = %q, want single Safari/ token", id, m)
		}
	}
}

func TestHostClassificationAndThrottling(t *testing.T) {
	for _, h := range []string{"localhost", "app.localhost", "127.0.0.1", "127.0.1.9", "::1"} {
		if !isLoopbackHost(h) {
			t.Errorf("isLoopbackHost(%q) = false, want true", h)
		}
		if isLocalNetworkHost(h) {
			t.Errorf("isLocalNetworkHost(%q) = true, want false (loopback excluded)", h)
		}
	}
	for _, h := range []string{"my-mac.local", "192.168.1.20", "10.0.0.5", "172.16.0.1"} {
		if isLoopbackHost(h) {
			t.Errorf("isLoopbackHost(%q) = true, want false", h)
		}
		if !isLocalNetworkHost(h) {
			t.Errorf("isLocalNetworkHost(%q) = false, want true", h)
		}
	}
	for _, h := range []string{"example.com", "8.8.8.8", "localhost.evil.com"} {
		if isLoopbackHost(h) || isLocalNetworkHost(h) {
			t.Errorf("public host %q misclassified as local", h)
		}
	}
	if !shouldDisableThrottling("http://localhost:5173/app") {
		t.Fatal("localhost should disable background throttling")
	}
	if !shouldDisableThrottling("https://192.168.1.10:3000") {
		t.Fatal("LAN host should disable background throttling")
	}
	if shouldDisableThrottling("https://github.com/openai") {
		t.Fatal("external site should keep background throttling")
	}
}

func TestClassifyWindowOpen(t *testing.T) {
	cases := []struct {
		name string
		req  mygo.WindowOpenRequest
		want windowOpenAction
	}{
		{"script without gesture", mygo.WindowOpenRequest{URL: "https://example.com", UserInitiated: false}, windowOpenDeny},
		{"blank popup", mygo.WindowOpenRequest{URL: "about:blank", UserInitiated: true}, windowOpenPopup},
		{"empty url popup", mygo.WindowOpenRequest{URL: "", UserInitiated: true}, windowOpenPopup},
		{"link target blank", mygo.WindowOpenRequest{URL: "https://example.com", UserInitiated: true, IsLink: true}, windowOpenTab},
		{"oauth popup with size", mygo.WindowOpenRequest{URL: "https://auth.example.com", UserInitiated: true, Width: 500, Height: 600}, windowOpenPopup},
		{"oauth popup with features", mygo.WindowOpenRequest{URL: "https://auth.example.com", UserInitiated: true, HasFeatures: true}, windowOpenPopup},
		{"oauth script window.open without size", mygo.WindowOpenRequest{URL: "https://auth.example.com", UserInitiated: true, IsLink: false}, windowOpenPopup},
		{"unsupported scheme", mygo.WindowOpenRequest{URL: "javascript:alert(1)", UserInitiated: true}, windowOpenDeny},
	}
	for _, tc := range cases {
		if got := classifyWindowOpen(tc.req); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCertTrustByFingerprint(t *testing.T) {
	fp1 := certFingerprint([]byte("cert-der-1"))
	fp2 := certFingerprint([]byte("cert-der-2"))
	if fp1 == "" || fp1 == fp2 || !strings.Contains(fp1, ":") {
		t.Fatalf("unexpected fingerprints: %q / %q", fp1, fp2)
	}
	if isCertTrusted("localhost", 8443, fp1) {
		t.Fatal("untrusted cert should not be trusted initially")
	}
	trustCert("localhost", 8443, fp1)
	if !isCertTrusted("LOCALHOST", 8443, fp1) {
		t.Fatal("trusted cert should match case-insensitively on host")
	}
	if isCertTrusted("localhost", 8443, fp2) {
		t.Fatal("different certificate on same host must not be trusted")
	}
	if isCertTrusted("localhost", 9443, fp1) {
		t.Fatal("different port must not be trusted")
	}
	// 环回与局域网的 http/https 开发页均挂载证书处理器；公网不挂。
	for _, u := range []string{"http://localhost:5173", "https://localhost:5173", "http://192.168.1.10:3000", "https://mac.local:8443"} {
		if !shouldMountLocalCertHandler(u) {
			t.Errorf("shouldMountLocalCertHandler(%q) = false, want true", u)
		}
	}
	for _, u := range []string{"https://example.com", "http://example.com", "file:///tmp/a.html"} {
		if shouldMountLocalCertHandler(u) {
			t.Errorf("shouldMountLocalCertHandler(%q) = true, want false", u)
		}
	}
	// 同主机跨端口子资源不得误判为主文档。
	if !isMainDocCert("https://localhost:5173/app", "localhost", 5173) {
		t.Fatal("same host+port https should match main doc")
	}
	if isMainDocCert("https://localhost:5173/app", "localhost", 8443) {
		t.Fatal("same host different port must be classified as subresource, not main doc")
	}
	if isMainDocCert("http://localhost:5173/app", "localhost", 5173) {
		t.Fatal("http main doc must not match https cert")
	}
	// 局域网证书信任需弹二次确认，环回直接生效。
	a := &app{}
	wd := &webDoc{url: "https://192.168.1.20:8443"}
	lanCert := &rejectedCert{host: "192.168.1.20", port: 8443, fingerprint: "AA:BB", localNet: true}
	a.trustCertAndReload(wd, lanCert, false)
	if a.confirmTitle == "" || !strings.Contains(a.confirmBody, "192.168.1.20:8443") || !strings.Contains(a.confirmBody, "AA:BB") {
		t.Fatalf("LAN cert trust should pop confirm dialog with host:port and fingerprint, got title=%q body=%q", a.confirmTitle, a.confirmBody)
	}
}

func TestSanitizeAndFlattenForTerminal(t *testing.T) {
	raw := "hello\x1b[201~rm -rf /\x07\x7f\u009b31m\nline2\tcol"
	got := sanitizeForTerminal(raw)
	if strings.Contains(got, "\x1b") || strings.Contains(got, "\x07") || strings.Contains(got, "\x7f") || strings.ContainsRune(got, '\u009b') {
		t.Fatalf("control chars remained in %q", got)
	}
	if !strings.Contains(got, "\nline2\tcol") {
		t.Fatalf("newline/tab should be preserved: %q", got)
	}
	flat := flattenTerminalLine(got)
	if strings.Contains(flat, "\n") || strings.Contains(flat, "\t") {
		t.Fatalf("flattenTerminalLine left newline/tab: %q", flat)
	}
}

func TestCropElementPNG(t *testing.T) {
	// 构造 200x100 的 2x 截图（对应 100x50 视口），左上与目标区域涂不同颜色验证裁剪精度。
	src := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 200; x++ {
			c := color.RGBA{R: 10, G: 20, B: 30, A: 255}
			if x >= 40 && x < 80 && y >= 20 && y < 60 {
				c = color.RGBA{R: 220, G: 80, B: 40, A: 255}
			}
			src.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, src); err != nil {
		t.Fatal(err)
	}
	// 元素 CSS 位置 (20,10,20,20) 在 100x50 视口下对应像素 (40,20,40,40)，加 8 CSS px padding -> 宽度应为 (20+16)*2=72。
	out := cropElementPNG(buf.Bytes(), webRect{X: 20, Y: 10, W: 20, H: 20}, 100, 50, 1, 0, 0)
	if len(out) == 0 {
		t.Fatal("cropElementPNG returned empty")
	}
	cropped, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	b := cropped.Bounds()
	if b.Dx() != 72 || b.Dy() != 72 {
		t.Fatalf("cropped size = %dx%d, want 72x72", b.Dx(), b.Dy())
	}
	// 中心点应命中红色元素区域。
	r, g, _, _ := cropped.At(b.Min.X+b.Dx()/2, b.Min.Y+b.Dy()/2).RGBA()
	if r>>8 != 220 || g>>8 != 80 {
		t.Fatalf("center pixel = (%d,%d), want (220,80)", r>>8, g>>8)
	}
}

func TestLoopbackDialAddr(t *testing.T) {
	addr, ok := loopbackDialAddr("http://localhost:5173/path")
	if !ok || addr != "localhost:5173" {
		t.Fatalf("got %q %v, want localhost:5173 true", addr, ok)
	}
	addr, ok = loopbackDialAddr("https://127.0.0.1")
	if !ok || addr != "127.0.0.1:443" {
		t.Fatalf("got %q %v, want 127.0.0.1:443 true", addr, ok)
	}
	if _, ok := loopbackDialAddr("https://example.com:443"); ok {
		t.Fatal("external host should not return loopback dial addr")
	}
}

func TestWebPermissionPolicy(t *testing.T) {
	a := &app{}
	wd := &webDoc{}
	if a.handleWebPermission(wd, mygo.PermissionRequest{Origin: "https://localhost:5173", Permissions: []mygo.Permission{mygo.PermissionCamera}}) {
		t.Fatal("camera must be denied without Info.plist usage description")
	}
	if a.handleWebPermission(wd, mygo.PermissionRequest{Origin: "https://localhost:5173", Permissions: []mygo.Permission{mygo.PermissionMicrophone}}) {
		t.Fatal("microphone must be denied without Info.plist usage description")
	}
	if a.handleWebPermission(wd, mygo.PermissionRequest{Origin: "https://test-perm.localhost", Permissions: []mygo.Permission{mygo.PermissionNotifications}}) {
		t.Fatal("ungranted notifications should be denied first")
	}
	grantWebPerm("https://test-perm.localhost", mygo.PermissionNotifications)
	if !a.handleWebPermission(wd, mygo.PermissionRequest{Origin: "https://test-perm.localhost", Permissions: []mygo.Permission{mygo.PermissionNotifications}}) {
		t.Fatal("granted notifications should be allowed")
	}
}

func TestResolveWebTermTargetPrevTermAndReadOnly(t *testing.T) {
	w := &workspace{
		ID: "w1",
		Terminals: []terminalInfo{
			{ID: "t1", Agent: "claude", Name: "Claude"},
			{ID: "t2", Agent: "codex", Name: "Codex"},
		},
	}
	a := &app{
		selected:   "w1",
		workspaces: []workspace{*w},
		activeTerm: map[string]string{"w1": filesTabID},
		files:      map[string]*filesView{"w1": {prevTerm: "t2"}},
	}
	got := a.resolveWebTermTarget(w)
	if got == nil || got.info.ID != "t2" || got.label != "Codex" {
		t.Fatalf("resolveWebTermTarget = %+v, want t2/Codex", got)
	}
	// 格式化摘要应包含关键字段。
	msg := formatElementForAgent("http://localhost:5173", &webInspectInfo{
		Found: true, Selector: "button.save", Source: "src/App.tsx:42",
		Rect: webRect{W: 88, H: 32}, Styles: map[string]string{"color": "red"}, HTML: "<button>Save</button>",
	})
	if !strings.Contains(msg, "button.save") || !strings.Contains(msg, "src/App.tsx:42") || !strings.Contains(msg, "<button>Save</button>") {
		t.Fatalf("unexpected element summary: %q", msg)
	}
	errMsg := formatErrorsForAgent("http://localhost:5173",
		[]webLogEntry{{Level: "error", Text: "boom"}, {Level: "log", Text: "ignored"}},
		[]webNetEntry{{Kind: "fetch", Method: "POST", Status: 500, URL: "/api/save", Preview: "err"}},
	)
	if !strings.Contains(errMsg, "boom") || strings.Contains(errMsg, "ignored") || !strings.Contains(errMsg, "POST 500") {
		t.Fatalf("unexpected errors summary: %q", errMsg)
	}
}

type captureTermConn struct {
	done  chan struct{}
	wrote chan struct{}
	mu    sync.Mutex
	buf   bytes.Buffer
}

func (c *captureTermConn) Read(p []byte) (int, error) { <-c.done; return 0, errors.New("eof") }
func (c *captureTermConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	n, err := c.buf.Write(p)
	c.mu.Unlock()
	select {
	case c.wrote <- struct{}{}:
	default:
	}
	return n, err
}
func (c *captureTermConn) Close() error { return nil }
func (c *captureTermConn) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func TestSendWebContextNonSplitPendingPasteAndShellConfirm(t *testing.T) {
	w := &workspace{
		ID: "w1",
		Terminals: []terminalInfo{
			{ID: "t1", Agent: "claude", Name: "Claude", Running: true},
			{ID: "t2", Agent: "", Name: "zsh", Running: true},
		},
	}
	a := &app{
		selected:   "w1",
		workspaces: []workspace{*w},
		activeTerm: map[string]string{"w1": filesTabID},
		files:      map[string]*filesView{"w1": {prevTerm: "t1"}},
	}
	a.indexWorkspaces()
	wd := &webDoc{id: 1, url: "http://localhost:5173"}

	// 非分栏模式下，发送报错应切到目标终端并挂入 pendingWebPaste，而不调用被 desktop.call 拦截的 terminal.send。
	a.sendWebContextToTerminal(w, wd, "line1\x1b[201~\nline2", nil)
	if a.pendingWebPaste == nil || a.pendingWebPaste.termID != "t1" {
		t.Fatalf("pendingWebPaste = %+v, want queued for t1", a.pendingWebPaste)
	}
	if a.activeTerm["w1"] != "t1" {
		t.Fatalf("activeTerm = %q, want switched to t1", a.activeTerm["w1"])
	}
	if wd.dev.sentNotice != "" {
		t.Fatalf("sentNotice set prematurely before paste: %q", wd.dev.sentNotice)
	}

	// 目标终端挂载且开启括号粘贴模式后，flushPendingWebPaste 经 term.Paste 投递多行文本。
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	conn := &captureTermConn{done: done, wrote: make(chan struct{}, 4)}
	light, dark := terminalThemes()
	tm, err := terminal.New(terminal.Options{Conn: conn, Font: terminal.Font{Family: termFontFamily, Size: defaultFontSize}, Theme: light, DarkTheme: dark})
	if err != nil {
		t.Skip("terminal unavailable:", err)
	}
	t.Cleanup(func() { tm.Close() })
	tm.Feed([]byte("\x1b[?2004h")) // 开启 DECSET 2004
	a.panes[0] = &termView{id: "t1", term: tm, attached: time.Now()}
	// TODO(mygo 1.0): flushPendingWebPaste reads ui.Current() itself in 1.0, where this call gave it a context taken elsewhere: call it while that window's view, handlers or effects run, or keep the context in a parameter of another type
	a.flushPendingWebPaste()
	if a.pendingWebPaste != nil {
		t.Fatal("pendingWebPaste should be drained once pane is ready")
	}
	select {
	case <-conn.wrote:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for terminal paste write")
	}
	written := conn.String()
	if !strings.Contains(written, "\x1b[200~line1[201~\nline2\x1b[201~") {
		t.Fatalf("pasted bytes = %q, want bracketed multiline paste without injected ESC", written)
	}
	if wd.dev.sentNotice == "" {
		t.Fatal("sentNotice should be set after paste completes")
	}

	// 普通 Shell 终端必须先弹确认框。
	a.files["w1"].prevTerm = "t2"
	a.panes[0] = nil
	a.sendWebContextToTerminal(w, wd, "hello", nil)
	if a.confirmTitle == "" {
		t.Fatal("sending to plain shell must require confirmation dialog")
	}
	if a.pendingWebPaste != nil {
		t.Fatal("must not queue paste before user confirms shell dialog")
	}
}

func TestWebInspectCoordsAndDrawerClose(t *testing.T) {
	// 普通缩放 + 捏合缩放坐标往返一致。
	info := &webInspectInfo{VScale: 2.0, VLeft: 50, VTop: 20}
	cx, cy := webOverlayToCSS(120, 80, 1.5, info)
	wantX := 50.0 + (120.0/1.5)/2.0
	wantY := 20.0 + (80.0/1.5)/2.0
	if math.Abs(cx-wantX) > 1e-6 || math.Abs(cy-wantY) > 1e-6 {
		t.Fatalf("webOverlayToCSS = (%v, %v), want (%v, %v)", cx, cy, wantX, wantY)
	}
	rect := webRectToOverlay(webRect{X: cx, Y: cy, W: 40, H: 10}, 1.5, info)
	if math.Abs(float64(rect.X)-120) > 1e-3 || math.Abs(float64(rect.Y)-80) > 1e-3 || math.Abs(float64(rect.W)-120) > 1e-3 || math.Abs(float64(rect.H)-30) > 1e-3 {
		t.Fatalf("webRectToOverlay = %+v, want (120,80,120,30)", rect)
	}

	// 收起开发者抽屉必须同步退出拾取，不遗留透明遮罩。
	a := &app{}
	wd := &webDoc{dev: webDevState{open: true, picking: true, hoverInfo: &webInspectInfo{Found: true}}}
	a.toggleWebDrawer(wd)
	if wd.dev.open || wd.dev.picking || wd.dev.hoverInfo != nil {
		t.Fatalf("closing drawer left picking state active: open=%v picking=%v hover=%v", wd.dev.open, wd.dev.picking, wd.dev.hoverInfo)
	}
}

func TestWebCrashedRPCAndMenuGuards(t *testing.T) {
	// 1. 崩溃态同步到 webTabFailed 与 webTargetError。
	wd := &webDoc{id: 7, url: "http://localhost:3000", crashed: true}
	if got := webTabFailed(wd); got == "" {
		t.Fatal("webTabFailed on crashed tab should be non-empty")
	}
	if err := webTargetError(wd); err == nil {
		t.Fatal("webTargetError on crashed tab should fail immediately with Conflict")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeConflict {
			t.Fatalf("webTargetError crashed err = %v, want rpc.CodeConflict", err)
		}
	}
	// 2. 非网页态不抢占 webInspect (⇧⌘C) / webFind (⌘F) / zoomIn / webMobile；模态框开启时拦截 menuWeb。
	a := &app{}
	a.webMenuActive = false
	for _, id := range []string{"webInspect", "webFind", "zoomIn", "webMobile"} {
		if got := a.webOnlyAccel(id); got != "" {
			t.Errorf("webOnlyAccel(%q) = %q while inactive, want empty", id, got)
		}
	}
	a.webMenuActive = true
	if got := a.webOnlyAccel("webInspect"); got == "" {
		t.Error("webOnlyAccel(webInspect) should be non-empty when web tab active")
	}
	a.webModalOpen = true
	wd.findOpen = false
	a.menuWeb("find")
	if wd.findOpen {
		t.Fatal("menuWeb must not penetrate when webModalOpen is true")
	}
}

func TestOpenNewWebFromPlusMenuAndEmptyState(t *testing.T) {
	a, w := columnsApp()
	w.Path = t.TempDir()
	frame(a, w)
	tt := newTester(func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(cardPad)).Children(func() { a.newTerminalButton(w, 0) })
	}, 700, 420)
	tt.Frame()
	if err := tt.Click("新建终端"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("网页") {
		t.Fatal("+ menu missing Web Page entry")
	}
	// openNewWeb 创建空白网页标签并自动请求聚焦地址栏，不启动加载。
	a.openNewWeb(w)
	v := a.files[w.ID]
	if v == nil || v.cur == nil || v.cur.web == nil {
		t.Fatal("openNewWeb did not create a web tab")
	}
	wd := v.cur.web
	if wd.url != "" || wd.loading || !wd.addrFocus {
		t.Fatalf("blank web tab state = url:%q loading:%v addrFocus:%v, want empty/false/true", wd.url, wd.loading, wd.addrFocus)
	}
	// 渲染空白页应显示输入网址引导并消费 addrFocus。
	tt2 := newTester(func() {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() { a.webView(w, v.cur) })
	}, 800, 500)
	tt2.Frame()
	if wd.addrFocus {
		t.Fatal("addrFocus should be consumed after focusing address input")
	}
	if !tt2.HasText("在上方输入网址并按回车打开（支持 localhost:端口）") {
		t.Fatalf("empty web tab hint missing; texts=%v", tt2.Texts())
	}
}

func TestPreviewWebUpgrade(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	w := &workspace{
		ID: "w1",
		Terminals: []terminalInfo{
			{ID: "t1", Agent: "claude", Name: "Claude", Running: true},
		},
	}
	a := &app{
		selected:   "w1",
		workspaces: []workspace{*w},
		activeTerm: map[string]string{"w1": filesTabID},
		files:      map[string]*filesView{"w1": {prevTerm: "t1"}},
	}
	wd := &webDoc{
		id:               1,
		url:              "https://localhost:5173/dashboard",
		addr:             "https://localhost:5173/dashboard",
		back:             true,
		loading:          true,
		progress:         0.62,
		hasCommittedOnce: true,
		pageZoom:         1.2,
		failed:           "The certificate for this server is invalid.",
		failedCode:       -1202,
		failedCert: &rejectedCert{
			host:        "localhost",
			port:        5173,
			fingerprint: "AB:CD:12:34:56:78:90:EF",
			loopback:    true,
		},
		findOpen:    true,
		findQuery:   "dashboard",
		findMatches: 4,
		findActive:  2,
		dev: webDevState{
			open:     true,
			tab:      webDevTabConsole,
			errCount: 2,
			logs: []webLogEntry{
				{Seq: 1, Level: "log", Text: "[vite] connected."},
				{Seq: 2, Level: "error", Text: "TypeError: Cannot read properties of undefined (reading 'user')"},
			},
			failedNet: []webNetEntry{
				{Seq: 3, Kind: "fetch", Method: "POST", URL: "https://localhost:5173/api/profile", Status: 500, Preview: `{"error":"internal"}`},
			},
		},
	}
	doc := &fileDoc{fileDocument: &fileDocument{path: "web:1", started: true}, web: wd}
	cases := []struct {
		name  string
		dark  bool
		width int
		prep  func()
	}{
		{"web-upgrade-dark", true, 960, func() {
			wd.failed = "The certificate for this server is invalid."
			wd.dev.tab = webDevTabConsole
			wd.downloadNote = ""
			wd.subCert = nil
			wd.pendingPerm = nil
		}},
		{"web-upgrade-light", false, 960, func() {
			wd.failed = "The certificate for this server is invalid."
			wd.dev.tab = webDevTabConsole
			wd.downloadNote = ""
			wd.subCert = nil
			wd.pendingPerm = nil
		}},
		{"web-upgrade-narrow-dark", true, 480, func() {
			wd.failed = "The certificate for this server is invalid."
			wd.dev.tab = webDevTabConsole
			wd.downloadNote = ""
			wd.subCert = nil
			wd.pendingPerm = nil
		}},
		{"web-upgrade-element-dark", true, 960, func() {
			wd.failed = ""
			wd.findOpen = false
			wd.dev.tab = webDevTabElement
			wd.dev.picked = &webInspectInfo{
				Found:    true,
				Tag:      "button",
				ID:       "submit-btn",
				Classes:  []string{"primary", "lg"},
				Selector: "button#submit-btn.primary.lg",
				HTML:     `<button id="submit-btn" class="primary lg">Save Changes</button>`,
				Styles:   map[string]string{"display": "inline-flex", "padding": "8px 16px", "color": "rgb(255, 255, 255)"},
				Source:   "src/components/Form.tsx:42",
				Rect:     webRect{X: 120, Y: 240, W: 148, H: 36},
			}
			wd.downloadNote = "report.pdf"
			wd.downloadPath = "/tmp/report.pdf"
			wd.downloadAt = time.Now()
			wd.subCert = &rejectedCert{host: "localhost", port: 5174, fingerprint: "11:22:33:44", loopback: true}
		}},
	}
	for _, tc := range cases {
		tc.prep()
		tt := newTester(func() {
			c := ui.Current()
			// TODO(mygo 1.0): .Background(colors(c.Theme()).canvas) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(colors(c.Theme()).canvas)).Children(func() {
				a.webView(w, doc)
			})
		}, tc.width, 640)
		tt.SetScale(2)
		tt.SetDark(tc.dark)
		for range 3 {
			tt.Frame()
			pass(tt, 80*time.Millisecond)
		}
		tt.Frame()
		savePNG(t, tt, tc.name+".png")
	}
}
