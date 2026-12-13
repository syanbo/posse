package app

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/egoist/mygo"
)

// fallbackSafariVersion 在本机读不到 Safari 版本时用作兜底，保证桌面 UA 含标准 Safari 标记。
const fallbackSafariVersion = "18.4"

var (
	desktopUAOnce sync.Once
	desktopUACach string
	safariVerRe   = regexp.MustCompile(`<key>CFBundleShortVersionString</key>\s*<string>([^<]+)</string>`)
)

// desktopWebUA 返回带标准 Safari 版本的桌面 UA，避免 WKWebView 默认 UA 缺 Safari/ 触发风控或降级。
func desktopWebUA() string {
	desktopUAOnce.Do(func() {
		desktopUACach = buildDesktopWebUA(readSafariVersion("/Applications/Safari.app/Contents/Info.plist"))
	})
	return desktopUACach
}

func readSafariVersion(plistPath string) string {
	raw, err := os.ReadFile(plistPath)
	if err != nil {
		return ""
	}
	m := safariVerRe.FindSubmatch(raw)
	if len(m) < 2 {
		return ""
	}
	return strings.TrimSpace(string(m[1]))
}

func buildDesktopWebUA(ver string) string {
	if ver == "" {
		ver = fallbackSafariVersion
	}
	return "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/" + ver + " Safari/605.1.15"
}

// isLoopbackHost 报告主机是否为本机环回地址（localhost、*.localhost、127.0.0.0/8、::1）。
// 不做 DNS 解析，防止 DNS rebinding 绕过主机名白名单。
func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" {
		return false
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		return ip.IsLoopback()
	}
	return false
}

// isLocalNetworkHost 报告主机是否为局域网私网 IP 或 .local（不含环回）。
func isLocalNetworkHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" || isLoopbackHost(h) {
		return false
	}
	if strings.HasSuffix(h, ".local") {
		return true
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		return ip.IsPrivate() || ip.IsLinkLocalUnicast()
	}
	return false
}

// shouldDisableThrottling 按首次打开的网址决定是否关闭 WebKit 后台节流：
// 环回和局域网开发页在切去终端后保持定时器与 WebContent 进程不被降频，外部站点照常节流省电。
func shouldDisableThrottling(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return false
	}
	h := u.Hostname()
	return isLoopbackHost(h) || isLocalNetworkHost(h)
}

// isCertErrorCode 报告 macOS WebKit 错误码是否属于服务器证书错误（NSURLErrorServerCertificate*）。
func isCertErrorCode(code int) bool {
	return code <= -1200 && code >= -1206
}

// certTrustKey 按 (主机, 端口, 叶子证书 SHA-256) 记录信任，严禁仅按主机名放行任意证书。
type certTrustKey struct {
	host        string
	port        int
	fingerprint string
}

type rejectedCert struct {
	host        string
	port        int
	fingerprint string
	reason      string
	loopback    bool
	localNet    bool
}

var (
	trustedCertMu sync.RWMutex
	trustedCerts  = map[certTrustKey]bool{}
)

func certFingerprint(der []byte) string {
	if len(der) == 0 {
		return ""
	}
	sum := sha256.Sum256(der)
	hexStr := strings.ToUpper(hex.EncodeToString(sum[:]))
	var b strings.Builder
	b.Grow(len(hexStr) + len(sum) - 1)
	for i := 0; i < len(hexStr); i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(hexStr[i : i+2])
	}
	return b.String()
}

func isCertTrusted(host string, port int, fp string) bool {
	if fp == "" {
		return false
	}
	trustedCertMu.RLock()
	defer trustedCertMu.RUnlock()
	return trustedCerts[certTrustKey{host: strings.ToLower(host), port: port, fingerprint: fp}]
}

func trustCert(host string, port int, fp string) {
	if fp == "" {
		return
	}
	trustedCertMu.Lock()
	trustedCerts[certTrustKey{host: strings.ToLower(host), port: port, fingerprint: fp}] = true
	trustedCertMu.Unlock()
}

func urlPort(u *url.URL) int {
	if u == nil {
		return 0
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err == nil && n > 0 {
			return n
		}
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return 443
	case "http":
		return 80
	default:
		return 0
	}
}

// shouldMountLocalCertHandler 报告页面是否可能访问本地自签名 HTTPS（环回或局域网的 http/https 开发页均挂载，公网不挂载）。
func shouldMountLocalCertHandler(link string) bool {
	u, err := url.Parse(link)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	h := u.Hostname()
	return isLoopbackHost(h) || isLocalNetworkHost(h)
}

// isMainDocCert 判定被拒证书是否属于当前主文档本身（必须同时匹配 https、主机名与端口，避免同机跨端口子资源误判）。
func isMainDocCert(pageURL, certHost string, certPort int) bool {
	u, err := url.Parse(pageURL)
	if err != nil || !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	if !strings.EqualFold(u.Hostname(), certHost) {
		return false
	}
	return urlPort(u) == certPort
}

// isWebPopupDecision 区分三种窗口打开行为：拒绝、在 Posse 侧边新开标签、或弹独立原生窗口保留 window.opener。
type windowOpenAction int

const (
	windowOpenDeny windowOpenAction = iota
	windowOpenTab
	windowOpenPopup
)

func classifyWindowOpen(req mygo.WindowOpenRequest) windowOpenAction {
	if !req.UserInitiated {
		return windowOpenDeny
	}
	u := strings.TrimSpace(req.URL)
	isBlank := u == "" || strings.EqualFold(u, "about:blank")
	if isBlank {
		return windowOpenPopup
	}
	if !webOpenable(u) {
		return windowOpenDeny
	}
	// 普通链接点击（<a target="_blank">）且无窗口特征时在 Posse 侧边开新标签；
	// 脚本调用 window.open(...)（!req.IsLink）默认弹紧凑原生子窗口以保留 window.opener 与 postMessage。
	if !req.IsLink || req.HasFeatures || req.Width > 0 || req.Height > 0 {
		return windowOpenPopup
	}
	return windowOpenTab
}

func clampPopupDim(v, def, minV, maxV int) int {
	if v <= 0 {
		return def
	}
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

// popupWindowOptions 为 OAuth/SSO 等脚本弹窗构造原生子窗口选项，保留 opener、Session 与标准桌面 UA。
func (a *app) popupWindowOptions(req mygo.WindowOpenRequest) *mygo.WindowOptions {
	w := clampPopupDim(req.Width, 520, 360, 1100)
	h := clampPopupDim(req.Height, 680, 320, 900)
	opts := &mygo.WindowOptions{
		Title:  appName(),
		Width:  w,
		Height: h,
		Parent: a.win,
		Page: mygo.PageOptions{
			NoBridge:  true,
			DevTools:  mygo.DevToolsEnabled,
			UserAgent: desktopWebUA(),
		},
	}
	if a.win != nil {
		if x, y := a.win.Position(); x != 0 || y != 0 {
			if mw, mh := a.win.Size(); mw > 0 && mh > 0 {
				opts.X = x + max((mw-w)/2, 0)
				opts.Y = y + max((mh-h)/2, 0)
			}
		}
	}
	return opts
}

// webPopupState 追踪与当前窗口关联的网页弹窗，以便 opener 关闭时一并回收、菜单按窗口分派。
type webPopupState struct {
	mu      sync.Mutex
	pending *webDoc
	popups  map[*mygo.Window]*webDoc
}

func (a *app) trackWebPopups() {
	if a.webPopups == nil {
		a.webPopups = &webPopupState{popups: map[*mygo.Window]*webDoc{}}
	}
	mygo.App.OnWindowCreated(func(w *mygo.Window) {
		if w == nil || w == a.win || w.Page() == nil {
			return
		}
		a.webPopups.mu.Lock()
		opener := a.webPopups.pending
		a.webPopups.pending = nil
		if opener != nil {
			a.webPopups.popups[w] = opener
		}
		a.webPopups.mu.Unlock()
		if opener == nil {
			return
		}

		p := w.Page()
		p.SetPermissionHandler(func(req mygo.PermissionRequest) bool {
			return a.handleWebPermission(opener, req)
		})
		// 弹窗共享本窗口会话已信任的本地自签名证书（仅查询，不自动新信）。
		p.SetCertificateErrorHandler(func(e mygo.CertificateError) bool {
			fp := certFingerprint(e.Certificate)
			port := 443
			if eu, pErr := url.Parse(e.URL); pErr == nil {
				if pNum := urlPort(eu); pNum > 0 {
					port = pNum
				}
			}
			return isCertTrusted(e.Host, port, fp)
		})
		w.OnClosed(func() {
			a.webPopups.mu.Lock()
			delete(a.webPopups.popups, w)
			a.webPopups.mu.Unlock()
		})
	})
}

func stepPopupZoom(win *mygo.Window, step float32) {
	if win == nil || win.Page() == nil {
		return
	}
	p := win.Page()
	if step == 0 {
		p.SetZoomFactor(1)
		return
	}
	cur := p.ZoomFactor()
	if cur <= 0 {
		cur = 1
	}
	next := cur + 0.1
	if step < 0 {
		next = cur - 0.1
	}
	next = min(max(math.Round(next*10)/10, 0.5), 3.0)
	p.SetZoomFactor(next)
}

func (a *app) isWebPopupWindow(w *mygo.Window) bool {
	if w == nil || w == a.win || a.webPopups == nil {
		return false
	}
	a.webPopups.mu.Lock()
	_, ok := a.webPopups.popups[w]
	a.webPopups.mu.Unlock()
	return ok
}

func (a *app) closePopupsFor(wd *webDoc) {
	if wd == nil || a.webPopups == nil {
		return
	}
	a.webPopups.mu.Lock()
	var targets []*mygo.Window
	for win, opener := range a.webPopups.popups {
		if opener == wd {
			targets = append(targets, win)
		}
	}
	a.webPopups.mu.Unlock()
	for _, win := range targets {
		win.Close()
	}
}

// --- 权限处理 ---

type pendingWebPerm struct {
	origin string
	kind   mygo.Permission
}

var (
	webPermMu      sync.RWMutex
	webPermGranted = map[string]bool{}
)

func webPermKey(origin string, kind mygo.Permission) string {
	return strings.ToLower(strings.TrimSpace(origin)) + "|" + string(kind)
}

func grantWebPerm(origin string, kind mygo.Permission) {
	webPermMu.Lock()
	webPermGranted[webPermKey(origin, kind)] = true
	webPermMu.Unlock()
}

// handleWebPermission 同步决定网页权限请求：
// 桌面 Info.plist 未声明相机/麦克风用途描述，放行会触发 macOS 强杀，因此当前一律拒绝；
// 定位与通知已授权则放行，未授权先拒绝并在页内顶部条提示用户显式允许。
func (a *app) handleWebPermission(wd *webDoc, req mygo.PermissionRequest) bool {
	if len(req.Permissions) == 0 {
		return false
	}
	for _, k := range req.Permissions {
		if k == mygo.PermissionCamera || k == mygo.PermissionMicrophone {
			return false
		}
	}
	allGranted := true
	var firstMissing mygo.Permission
	webPermMu.RLock()
	for _, k := range req.Permissions {
		if !webPermGranted[webPermKey(req.Origin, k)] {
			allGranted = false
			if firstMissing == "" {
				firstMissing = k
			}
		}
	}
	webPermMu.RUnlock()
	if allGranted {
		return true
	}
	if wd != nil && a.win != nil && firstMissing != "" {
		origin := req.Origin
		a.win.Update(func() {
			wd.pendingPerm = &pendingWebPerm{origin: origin, kind: firstMissing}
			a.markDirty()
		})
	}
	return false
}

// --- localhost 自动重试探测 ---

func loopbackDialAddr(rawURL string) (string, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	host := u.Hostname()
	if !isLoopbackHost(host) {
		return "", false
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	if _, err := strconv.Atoi(port); err != nil {
		return "", false
	}
	return net.JoinHostPort(host, port), true
}

func (a *app) maybeProbeLoopbackRetry(wd *webDoc) {
	if wd == nil || wd.failed == "" || wd.crashed || wd.failedCert != nil || wd.retryProbing {
		return
	}
	addr, ok := loopbackDialAddr(wd.url)
	if !ok {
		return
	}
	now := time.Now()
	if !wd.lastRetryProbe.IsZero() && now.Sub(wd.lastRetryProbe) < time.Second {
		return
	}
	wd.lastRetryProbe = now
	wd.retryProbing = true
	targetURL := wd.url
	go func() {
		conn, err := net.DialTimeout("tcp", addr, 350*time.Millisecond)
		if err == nil {
			conn.Close()
		}
		if a.win == nil {
			return
		}
		a.win.Update(func() {
			wd.retryProbing = false
			if err == nil && wd.view != nil && !wd.view.IsDestroyed() && wd.failed != "" && !wd.crashed && wd.failedCert == nil && wd.url == targetURL {
				a.reloadWeb(wd)
				a.markDirty()
			}
		})
	}()
}

// --- 终端粘贴安全清洗 ---

// sanitizeForTerminal 剔除页面文本中的控制字符（C0 保留 \n 和 \t，剔除 ESC、C1 和 DEL），
// 防止恶意网页构造 \x1b[201~ 等序列逃逸括号粘贴或在终端注入命令。
func sanitizeForTerminal(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\r' {
			continue
		}
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
			continue
		}
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) || r == unicode.ReplacementChar {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// flattenTerminalLine 在终端未开启括号粘贴模式时将多行压缩为单行，避免换行被当成回车直接执行。
func flattenTerminalLine(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	return strings.TrimSpace(s)
}
