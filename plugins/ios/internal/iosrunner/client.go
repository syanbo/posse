package iosrunner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"posse/internal/deviceui"
	"posse/plugins/ios/internal/iosdevice"
)

type ctxKeyDesktopInput struct{}
type ctxKeyScreenHint struct{}

type screenHint struct {
	w float64
	h float64
}

// WithDesktopInput 标记当前请求来自桌面投屏交互，不计入外部 CLI 在途任务计数。
func WithDesktopInput(ctx context.Context) context.Context {
	return context.WithValue(ctx, ctxKeyDesktopInput{}, true)
}

// WithScreenHint 附带当前投屏画布实测逻辑宽高，供 RunnerServer 免 XPC 判定横竖屏轴向。
func WithScreenHint(ctx context.Context, w, h float64) context.Context {
	if w <= 0 || h <= 0 {
		return ctx
	}
	return context.WithValue(ctx, ctxKeyScreenHint{}, screenHint{w: w, h: h})
}

func isDesktopInputCtx(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(ctxKeyDesktopInput{}).(bool)
	return v
}

func screenHintFromCtx(ctx context.Context) (float64, float64, bool) {
	if ctx == nil {
		return 0, 0, false
	}
	h, ok := ctx.Value(ctxKeyScreenHint{}).(screenHint)
	if !ok || h.w <= 0 || h.h <= 0 {
		return 0, 0, false
	}
	return h.w, h.h, true
}

// Client 通过 usbmuxd USB 隧道与运行在真机 127.0.0.1:<port> 的 PosseIOSRunner HTTP 服务通信。
type Client struct {
	udid            string
	port            uint16
	token           string
	http            *http.Client
	tr              *http.Transport
	muxDeviceID     atomic.Int32
	cliInFlight     atomic.Int32
	dirtyAfterAbort atomic.Bool
}

// NewClient 创建指向目标真机本地端口的 Runner 客户端（启用 HTTP/1.1 Keep-Alive 长连接复用与实例级 DeviceID 缓存）。
func NewClient(udid string, port uint16, token string) *Client {
	c := &Client{
		udid:  udid,
		port:  port,
		token: token,
	}
	tr := &http.Transport{
		MaxIdleConns:        6,
		MaxIdleConnsPerHost: 6,
		IdleConnTimeout:     30 * time.Second,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return c.dialRunner(ctx)
		},
	}
	c.tr = tr
	c.http = &http.Client{Transport: tr}
	return c
}

func (c *Client) dialRunner(ctx context.Context) (net.Conn, error) {
	if cachedID := int(c.muxDeviceID.Load()); cachedID > 0 {
		conn, err := iosdevice.ConnectMuxDeviceID(ctx, cachedID, c.port)
		if err == nil {
			return wrapPeekableConn(conn), nil
		}
		c.muxDeviceID.Store(0)
	}
	dev, err := iosdevice.ResolveMuxDevice(ctx, c.udid)
	if err != nil {
		return nil, err
	}
	conn, err := iosdevice.ConnectMuxDeviceID(ctx, dev.DeviceID, c.port)
	if err != nil {
		return nil, err
	}
	c.muxDeviceID.Store(int32(dev.DeviceID))
	return wrapPeekableConn(conn), nil
}

// NeedPreemptCancel 判断当前是否需要向 Runner 发送一次 /cancel 抢占外部 CLI/Agent 在途或已被中止的远端任务。
func (c *Client) NeedPreemptCancel() bool {
	if c == nil {
		return false
	}
	return c.cliInFlight.Load() > 0 || c.dirtyAfterAbort.Swap(false)
}

// MarkPreemptDirty 标记远端可能残留未完成的外部任务（如开启 Manual Hold 接管时触发）。
func (c *Client) MarkPreemptDirty() {
	if c != nil {
		c.dirtyAfterAbort.Store(true)
	}
}

func isRunnerUIQueuePath(path string) bool {
	if idx := strings.IndexByte(path, '?'); idx >= 0 {
		path = path[:idx]
	}
	switch path {
	case "/status", "/locked", "/cancel", "/shutdown":
		return false
	default:
		return true
	}
}

// PathPoint 描述单条手势轨迹上的逻辑点与相对毫秒时间戳。
type PathPoint struct {
	X   float64 `json:"x"`
	Y   float64 `json:"y"`
	TMs int     `json:"tMs"`
}

// StatusResponse 对应 GET /status 返回体。
type StatusResponse struct {
	OK          bool   `json:"ok"`
	Ready       bool   `json:"ready"`
	PID         int    `json:"pid"`
	CancelEpoch uint64 `json:"cancelEpoch"`
	Screen      struct {
		W     float64 `json:"w"`
		H     float64 `json:"h"`
		Scale float64 `json:"scale"`
	} `json:"screen"`
}

// ObserveNode 对应 GET /observe 中的单个 AX 节点（逻辑点坐标）。
type ObserveNode struct {
	Type     string     `json:"type"`
	Label    string     `json:"label"`
	Title    string     `json:"title"`
	ID       string     `json:"id"`
	Value    string     `json:"value"`
	Enabled  bool       `json:"enabled"`
	Selected bool       `json:"selected"`
	Focused  bool       `json:"focused"`
	Secure   bool       `json:"secure"`
	Traits   []string   `json:"traits"`
	Frame    [4]float64 `json:"frame"` // [x, y, w, h] in iOS logical points
}

// ObserveResponse 对应 GET /observe 返回体。
type ObserveResponse struct {
	OK                    bool    `json:"ok"`
	Bundle                string  `json:"bundle"`
	ElapsedMs             int     `json:"elapsedMs"`
	Orientation           string  `json:"orientation"`
	Scale                 float64 `json:"scale"`
	Partial               bool    `json:"partial"`
	HasFocusedSecureField bool    `json:"hasFocusedSecureField"`
	RootFrame             struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
		W float64 `json:"w"`
		H float64 `json:"h"`
	} `json:"rootFrame"`
	Nodes []ObserveNode `json:"nodes"`
	Error string        `json:"error,omitempty"`
}

// AlertResponse 对应 POST /alert 返回体。
type AlertResponse struct {
	OK      bool     `json:"ok"`
	Present bool     `json:"present"`
	Title   string   `json:"title,omitempty"`
	Tapped  string   `json:"tapped,omitempty"`
	Buttons []string `json:"buttons,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// TypeRequest 对应 POST /type 请求体。
type TypeRequest struct {
	Text   string   `json:"text"`
	X      *float64 `json:"x,omitempty"`
	Y      *float64 `json:"y,omitempty"`
	Clear  bool     `json:"clear,omitempty"`
	Enter  bool     `json:"enter,omitempty"`
	Bundle string   `json:"bundle,omitempty"`
}

// TypeResponse 对应 POST /type 返回体（含密码框焦点回传用于强制熔断后续 OCR）。
type TypeResponse struct {
	OK              bool   `json:"ok"`
	Bundle          string `json:"bundle,omitempty"`
	KeyboardVisible bool   `json:"keyboardVisible,omitempty"`
	FocusedSecure   bool   `json:"focusedSecure,omitempty"`
	Error           string `json:"error,omitempty"`
}

func (c *Client) doJSON(ctx context.Context, method, path string, reqBody any, out any) error {
	trackCLI := isRunnerUIQueuePath(path) && !isDesktopInputCtx(ctx)
	gotServerResp := false
	if trackCLI {
		c.cliInFlight.Add(1)
		defer func() {
			c.cliInFlight.Add(-1)
			// 若 CLI 请求未拿到服务端 HTTP 响应即因 reclaim/取消/超时退出，远端 uiQueue 仍可能留有排队任务。
			if !gotServerResp {
				c.dirtyAfterAbort.Store(true)
			}
		}()
	}

	var payload []byte
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		payload = b
	}

	var resp *http.Response
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		var bodyReader io.Reader
		if payload != nil {
			bodyReader = bytes.NewReader(payload)
		}
		req, rerr := http.NewRequestWithContext(ctx, method, "http://127.0.0.1"+path, bodyReader)
		if rerr != nil {
			return rerr
		}
		if c.token != "" {
			req.Header.Set("X-Posse-Token", c.token)
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err = c.http.Do(req)
		if err == nil {
			break
		}
		// 仅当写前 MSG_PEEK 探活发现空闲连接已关闭（0 字节写出）时重拨重试一次，绝不重放已发出的写操作。
		if attempt == 0 && errors.Is(err, errStaleIdleConn) {
			continue
		}
		return err
	}
	gotServerResp = true
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		// 多机插拔导致缓存的 usbmuxd DeviceID 漂移到另一台 Runner 时清缓存并回收旧连接以便自愈。
		c.muxDeviceID.Store(0)
		if c.tr != nil {
			c.tr.CloseIdleConnections()
		}
	}
	if resp.StatusCode == http.StatusConflict {
		return errors.New("action canceled by user takeover")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errEnv struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errEnv) == nil && errEnv.Error != "" {
			return errors.New(errEnv.Error)
		}
		return fmt.Errorf("runner %s %s: HTTP %d", method, path, resp.StatusCode)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode runner %s response: %w", path, err)
		}
	}
	return nil
}

func (c *Client) Status(ctx context.Context) (StatusResponse, error) {
	var res StatusResponse
	err := c.doJSON(ctx, http.MethodGet, "/status", nil, &res)
	return res, err
}

func (c *Client) Locked(ctx context.Context) (bool, error) {
	var res struct {
		OK     bool `json:"ok"`
		Locked bool `json:"locked"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/locked", nil, &res)
	return res.Locked, err
}

func (c *Client) Cancel(ctx context.Context) (uint64, error) {
	var res struct {
		OK          bool   `json:"ok"`
		CancelEpoch uint64 `json:"cancelEpoch"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/cancel", map[string]any{}, &res)
	return res.CancelEpoch, err
}

func (c *Client) Shutdown(ctx context.Context) error {
	sctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	return c.doJSON(sctx, http.MethodPost, "/shutdown", map[string]any{}, nil)
}

func (c *Client) Observe(ctx context.Context, bundle string, maxDepth, maxNodes int) (ObserveResponse, error) {
	q := url.Values{}
	if strings.TrimSpace(bundle) != "" {
		q.Set("bundle", strings.TrimSpace(bundle))
	}
	if maxDepth > 0 {
		q.Set("maxDepth", strconv.Itoa(maxDepth))
	}
	if maxNodes > 0 {
		q.Set("maxNodes", strconv.Itoa(maxNodes))
	}
	path := "/observe"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var res ObserveResponse
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &res); err != nil {
		return res, err
	}
	if !res.OK {
		return res, errors.New(cmpErr(res.Error, "runner observe failed"))
	}
	return res, nil
}

func attachScreenHint(ctx context.Context, body map[string]any) map[string]any {
	if sw, sh, ok := screenHintFromCtx(ctx); ok {
		body["screenW"] = sw
		body["screenH"] = sh
	}
	return body
}

func (c *Client) Tap(ctx context.Context, x, y float64, doubleTap bool) error {
	return c.checkAction(ctx, "/tap", attachScreenHint(ctx, map[string]any{"x": x, "y": y, "double": doubleTap}))
}

func (c *Client) Press(ctx context.Context, x, y float64, durationMs int) error {
	return c.checkAction(ctx, "/press", attachScreenHint(ctx, map[string]any{"x": x, "y": y, "durationMs": durationMs}))
}

func (c *Client) Swipe(ctx context.Context, x1, y1, x2, y2 float64, durationMs int) error {
	return c.checkAction(ctx, "/swipe", attachScreenHint(ctx, map[string]any{
		"x1": x1, "y1": y1, "x2": x2, "y2": y2, "durationMs": durationMs,
	}))
}

func (c *Client) DragPath(ctx context.Context, points []PathPoint) error {
	return c.checkAction(ctx, "/dragpath", attachScreenHint(ctx, map[string]any{"points": points}))
}

func (c *Client) Pinch(ctx context.Context, cx, cy, scale float64, durationMs int) error {
	return c.checkAction(ctx, "/pinch", attachScreenHint(ctx, map[string]any{
		"cx": cx, "cy": cy, "scale": scale, "durationMs": durationMs,
	}))
}

func (c *Client) Type(ctx context.Context, req TypeRequest) (TypeResponse, error) {
	var res TypeResponse
	if err := c.doJSON(ctx, http.MethodPost, "/type", req, &res); err != nil {
		return res, err
	}
	if !res.OK {
		return res, errors.New(cmpErr(res.Error, "runner type failed"))
	}
	return res, nil
}

// TypeFast 仅供桌面投屏交互使用：走 Runner 免无障碍树快速文本合成路径，
// 刻意不返回 TypeResponse，从类型层阻断 CLI 误用绕过密码框 OCR 熔断检查。
func (c *Client) TypeFast(ctx context.Context, text string) error {
	return c.checkAction(ctx, "/type", attachScreenHint(ctx, map[string]any{
		"text": text,
		"fast": true,
	}))
}

func (c *Client) Key(ctx context.Context, key, bundle string) error {
	return c.KeyWithMods(ctx, key, bundle, nil)
}

func (c *Client) KeyWithMods(ctx context.Context, key, bundle string, mods []string) error {
	body := map[string]any{"key": key, "bundle": bundle}
	if len(mods) > 0 {
		body["mods"] = mods
	}
	return c.checkAction(ctx, "/key", body)
}

// KeyFast 仅供桌面投屏交互使用：走 Runner 免无障碍树快速按键与快捷键合成路径。
func (c *Client) KeyFast(ctx context.Context, key string, mods []string) error {
	body := map[string]any{"key": key, "fast": true}
	if len(mods) > 0 {
		body["mods"] = mods
	}
	return c.checkAction(ctx, "/key", attachScreenHint(ctx, body))
}

func (c *Client) Activate(ctx context.Context, bundle string) error {
	return c.checkAction(ctx, "/activate", map[string]any{"bundle": bundle})
}

func (c *Client) Alert(ctx context.Context, action, label string) (AlertResponse, error) {
	var res AlertResponse
	err := c.doJSON(ctx, http.MethodPost, "/alert", map[string]any{"action": action, "label": label}, &res)
	if err != nil {
		return res, err
	}
	if !res.OK {
		return res, errors.New(cmpErr(res.Error, "alert action failed"))
	}
	return res, nil
}

func (c *Client) Perform(ctx context.Context, x, y float64, action string, value *float64, bundle string) error {
	body := map[string]any{"x": x, "y": y, "action": action, "bundle": bundle}
	if value != nil {
		body["value"] = *value
	}
	return c.checkAction(ctx, "/perform", body)
}

func (c *Client) checkAction(ctx context.Context, path string, body any) error {
	var res struct {
		OK    bool   `json:"ok"`
		Error string `json:"error,omitempty"`
	}
	if err := c.doJSON(ctx, http.MethodPost, path, body, &res); err != nil {
		return err
	}
	if !res.OK {
		return errors.New(cmpErr(res.Error, "runner action failed"))
	}
	return nil
}

func cmpErr(msg, fallback string) string {
	if strings.TrimSpace(msg) != "" {
		return msg
	}
	return fallback
}

// ToDeviceUIObservation 将 Runner 逻辑点 AX 树映射为统一物理像素空间的 deviceui.Observation。
// 当 physicalW/physicalH 传入当前 CoreMediaIO 帧尺寸时按比例精确对齐，否则按 scale 计算。
func ToDeviceUIObservation(resp ObserveResponse, physicalW, physicalH int) *deviceui.Observation {
	scale := resp.Scale
	if scale <= 0 {
		scale = 3.0
	}
	rootW := resp.RootFrame.W
	rootH := resp.RootFrame.H
	if rootW <= 0 {
		rootW = 393
	}
	if rootH <= 0 {
		rootH = 852
	}
	sx, sy := scale, scale
	outW := int(math.Round(rootW * scale))
	outH := int(math.Round(rootH * scale))
	if physicalW > 0 && physicalH > 0 {
		outW, outH = physicalW, physicalH
		sx = float64(physicalW) / rootW
		sy = float64(physicalH) / rootH
	}

	allNodes := make([]deviceui.Node, 0, len(resp.Nodes))
	nodes := make([]deviceui.Node, 0, len(resp.Nodes))
	allIdx := make([]int, 0, len(resp.Nodes))
	for _, n := range resp.Nodes {
		x1 := int(math.Round(n.Frame[0] * sx))
		y1 := int(math.Round(n.Frame[1] * sy))
		x2 := int(math.Round((n.Frame[0] + n.Frame[2]) * sx))
		y2 := int(math.Round((n.Frame[1] + n.Frame[3]) * sy))
		if x2 <= x1 || y2 <= y1 {
			continue
		}
		text := strings.TrimSpace(n.Title)
		if text == "" {
			text = strings.TrimSpace(n.Value)
		}
		if text == "" {
			text = strings.TrimSpace(n.Label)
		}
		label := strings.TrimSpace(n.Label)
		if n.Secure {
			text = ""
		}
		traits := append([]string(nil), n.Traits...)
		if isClickableRole(n.Type) {
			traits = appendUniqueTrait(traits, "clickable")
		}
		if n.Type == "TextField" || n.Type == "SecureTextField" || n.Type == "SearchField" || n.Type == "TextView" {
			traits = appendUniqueTrait(traits, "editable")
		}
		if isScrollableContainerRole(n.Type) {
			traits = appendUniqueTrait(traits, "scrollable")
		}
		if n.Secure {
			traits = appendUniqueTrait(traits, "password")
		}
		node := deviceui.Node{
			Type:       n.Type,
			Text:       text,
			Label:      label,
			ResourceID: strings.TrimSpace(n.ID),
			Package:    resp.Bundle,
			Traits:     slices.Clip(traits),
			Bounds:     deviceui.Rect{Left: x1, Top: y1, Right: x2, Bottom: y2},
		}
		allNodes = append(allNodes, node)
		// 无文本/ID 的纯滚动容器仅保留在 AllNodes 供遮挡检测与 scroll-to 定位容器，不进入 Nodes 避免稀释稀疏 OCR 阈值或占 [eN] 编号。
		if isScrollableContainerRole(n.Type) && text == "" && label == "" && node.ResourceID == "" {
			continue
		}
		node.Ref = fmt.Sprintf("e%d", len(nodes)+1)
		nodes = append(nodes, node)
		allIdx = append(allIdx, len(allNodes)-1)
	}

	deviceui.MarkOverlappingOccludedNodes(nodes, allNodes, allIdx, outW, outH)

	partialReason := ""
	if resp.Partial {
		partialReason = "runner_partial"
	}
	return &deviceui.Observation{
		CapturedAt:        time.Now(),
		Source:            "posse-ios-runner",
		Width:             outW,
		Height:            outH,
		ForegroundPackage: resp.Bundle,
		Partial:           resp.Partial,
		PartialReason:     partialReason,
		Nodes:             nodes,
		AllNodes:          allNodes,
	}
}

func isScrollableContainerRole(role string) bool {
	switch role {
	case "ScrollView", "Table", "CollectionView":
		return true
	default:
		return false
	}
}

func appendUniqueTrait(traits []string, t string) []string {
	for _, existing := range traits {
		if existing == t {
			return traits
		}
	}
	return append(traits, t)
}

func isClickableRole(role string) bool {
	switch role {
	case "Button", "Cell", "Link", "Switch", "Toggle", "Slider", "Tab", "TextField", "SecureTextField", "SearchField", "TextView", "Icon", "SegmentedControl", "Stepper":
		return true
	default:
		return false
	}
}
