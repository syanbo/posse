package main

import (
	"context"
	"fmt"
	"image"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"posse/internal/deviceui"
	"posse/plugins/ios/internal/iossim"
)

// simFillSession 抽象模拟器文本填充所需的会话能力，便于单测验证中文粘贴与聚焦回退逻辑。
type simFillSession interface {
	Touch(action iossim.TouchAction, x, y, w, h int) error
	Key(usage uint32) error
	KeyChord(mods []uint32, usage uint32) error
	TypeTextFast(text string) (bool, error)
	CopyPasteboard(ctx context.Context, text string) error
	TrySetFocusedAXValue(text string) bool
	Observe(ctx context.Context) (*deviceui.Observation, error)
}

type simFillOptions struct {
	Target            *image.Point
	Width             int
	Height            int
	Text              string
	ClearFirst        bool
	PressEnter        bool
	IsPassword        bool
	TargetByCoord     bool
	OnPasteboardWrite func(text string)
}

func obsTapDims(obs *deviceui.Observation, opts simFillOptions) (int, int) {
	if obs != nil && obs.Width > 0 && obs.Height > 0 {
		return obs.Width, obs.Height
	}
	return opts.Width, opts.Height
}

func canUseFastASCII(text string) bool {
	return iossim.IsFastASCIIText(text) && !strings.ContainsAny(text, "\r\n")
}

func performSimTap(ctx context.Context, sess simFillSession, pt image.Point, w, h int, hold time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if hold <= 0 {
		hold = 40 * time.Millisecond
	}
	touch := sess.Touch
	if uiToucher, ok := sess.(interface {
		TouchUI(action iossim.TouchAction, x, y, w, h int) error
	}); ok {
		touch = uiToucher.TouchUI
	}
	if err := touch(iossim.TouchDown, pt.X, pt.Y, w, h); err != nil {
		return err
	}
	if err := sleepCtx(ctx, hold); err != nil {
		_ = touch(iossim.TouchUp, pt.X, pt.Y, w, h)
		return err
	}
	return touch(iossim.TouchUp, pt.X, pt.Y, w, h)
}

func isEditableNode(n deviceui.Node) bool {
	return n.Type == "input" || n.HasTrait("editable")
}

func rectContainsPoint(r deviceui.Rect, pt image.Point) bool {
	return r.Valid() && pt.X >= r.Left && pt.X <= r.Right && pt.Y >= r.Top && pt.Y <= r.Bottom
}

func rectArea(r deviceui.Rect) int {
	if !r.Valid() {
		return 0
	}
	return (r.Right - r.Left) * (r.Bottom - r.Top)
}

func rectOverlaps(a, b deviceui.Rect) bool {
	if !a.Valid() || !b.Valid() {
		return false
	}
	return a.Left < b.Right && a.Right > b.Left && a.Top < b.Bottom && a.Bottom > b.Top
}

func nodeVisibleText(n *deviceui.Node) string {
	if n == nil {
		return ""
	}
	if n.Text != "" {
		return n.Text
	}
	return n.Label
}

func collectObservationNodes(obs *deviceui.Observation) []deviceui.Node {
	if obs == nil {
		return nil
	}
	if len(obs.AllNodes) > 0 {
		return obs.AllNodes
	}
	return obs.Nodes
}

func hasAnyEditableNode(obs *deviceui.Observation) bool {
	for _, n := range collectObservationNodes(obs) {
		if isEditableNode(n) {
			return true
		}
	}
	return false
}

// findTrackedEditableNode 定位当前待写入的目标输入框：优先匹配包含点击坐标的最小可编辑节点，
// 其次匹配已聚焦输入框，最后在页面仅存在单个输入框时兜底返回。
func findTrackedEditableNode(obs *deviceui.Observation, target *image.Point, prevBounds deviceui.Rect) *deviceui.Node {
	if obs == nil {
		return nil
	}
	nodes := collectObservationNodes(obs)
	var (
		bestAtTarget *deviceui.Node
		bestArea     = -1
		focused      *deviceui.Node
		bestOverlap  *deviceui.Node
		onlyEditable *deviceui.Node
		editableCnt  int
	)
	for i := range nodes {
		n := &nodes[i]
		if !isEditableNode(*n) {
			continue
		}
		editableCnt++
		if editableCnt == 1 {
			onlyEditable = n
		} else {
			onlyEditable = nil
		}
		if n.HasTrait("focused") && focused == nil {
			focused = n
		}
		if target != nil && rectContainsPoint(n.Bounds, *target) {
			area := rectArea(n.Bounds)
			if bestAtTarget == nil || (area > 0 && area < bestArea) {
				bestAtTarget = n
				bestArea = area
			}
		}
		if prevBounds.Valid() && rectOverlaps(n.Bounds, prevBounds) && bestOverlap == nil {
			bestOverlap = n
		}
	}
	if bestAtTarget != nil {
		return bestAtTarget
	}
	if focused != nil {
		return focused
	}
	if bestOverlap != nil {
		return bestOverlap
	}
	// 当坐标点击模式未能命中任何输入框、且页面存在多个输入框时，避免盲选错误字段。
	if target == nil && onlyEditable != nil {
		return onlyEditable
	}
	return nil
}

func findEditableContainingPoint(obs *deviceui.Observation, pt image.Point) *deviceui.Node {
	if obs == nil {
		return nil
	}
	var best *deviceui.Node
	bestArea := -1
	for _, n := range collectObservationNodes(obs) {
		if !isEditableNode(n) || !rectContainsPoint(n.Bounds, pt) {
			continue
		}
		area := rectArea(n.Bounds)
		if best == nil || (area > 0 && area < bestArea) {
			cp := n
			best = &cp
			bestArea = area
		}
	}
	return best
}

func hasFocusedEditable(obs *deviceui.Observation) bool {
	for _, n := range collectObservationNodes(obs) {
		if isEditableNode(n) && n.HasTrait("focused") {
			return true
		}
	}
	return false
}

// findEditMenuAction 在 AXP 树中查找 iOS 原生编辑菜单项（如「粘贴」/「Paste」、「允许粘贴」/「Allow Paste」、「全选」/「Select All」），
// 排除输入框本体并优先选择离目标输入框最近的紧凑菜单按钮。
func findEditMenuAction(obs *deviceui.Observation, inputBounds deviceui.Rect, labels ...string) *deviceui.Node {
	if obs == nil {
		return nil
	}
	matchLabel := func(s string) bool {
		s = strings.TrimSpace(s)
		if s == "" {
			return false
		}
		for _, want := range labels {
			if strings.EqualFold(s, want) {
				return true
			}
		}
		return false
	}
	var best *deviceui.Node
	bestDist := 1 << 30
	const maxMenuDistSq = 650 * 650
	inCenter := inputBounds.Center()
	inArea := rectArea(inputBounds)
	for _, n := range collectObservationNodes(obs) {
		if isEditableNode(n) || !n.Bounds.Valid() {
			continue
		}
		if !matchLabel(n.Text) && !matchLabel(n.Label) {
			continue
		}
		// 多行 UITextView 内部可能浮出紧凑的原生「粘贴」菜单：仅跳过与输入框尺寸相近的内部文案，不误杀紧凑弹窗按钮。
		if inputBounds.Valid() && rectContainsPoint(inputBounds, n.Bounds.Center()) {
			if inArea <= 0 || rectArea(n.Bounds)*4 >= inArea {
				continue
			}
		}
		dist := 0
		if inputBounds.Valid() {
			c := n.Bounds.Center()
			dx := c.X - inCenter.X
			dy := c.Y - inCenter.Y
			dist = dx*dx + dy*dy
			// 限制候选按钮到目标输入框的最大距离，防止误点页面远端同名业务按钮。
			if !rectContainsPoint(inputBounds, c) && dist > maxMenuDistSq {
				continue
			}
		}
		if best == nil || dist < bestDist {
			cp := n
			best = &cp
			bestDist = dist
		}
	}
	return best
}

func stripWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if !unicode.IsSpace(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// verifySimFillResult 校验目标文本是否真实写入输入框：
// 必须同时满足内容发生预期变化且包含目标文本（兼容自动插入空格的手机号/卡号等格式化输入框）。
func verifySimFillResult(beforeText, afterText, wantText string, clearFirst bool) bool {
	if wantText == "" {
		if clearFirst {
			return afterText == ""
		}
		return true
	}
	if afterText == "" {
		return false
	}
	if clearFirst {
		// 若清空失败导致旧文本完整残留且目标仅是其子串（例如原值 "hello world" 写入 "hello"），判失败。
		if beforeText != "" && beforeText != wantText && strings.Contains(afterText, beforeText) {
			return false
		}
		if afterText == wantText || strings.Contains(afterText, wantText) {
			return true
		}
		nw, na := stripWhitespace(wantText), stripWhitespace(afterText)
		if nw == "" {
			return false
		}
		nb := stripWhitespace(beforeText)
		if nb != "" && nb != nw && strings.Contains(na, nb) {
			return false
		}
		return na == nw || strings.Contains(na, nw)
	}
	if afterText == beforeText {
		return false
	}
	if strings.Contains(afterText, wantText) {
		if strings.Contains(beforeText, wantText) {
			return strings.Count(afterText, wantText) > strings.Count(beforeText, wantText)
		}
		return true
	}
	nw, na := stripWhitespace(wantText), stripWhitespace(afterText)
	if nw != "" && strings.Contains(na, nw) {
		nb := stripWhitespace(beforeText)
		if strings.Contains(nb, nw) {
			return strings.Count(na, nw) > strings.Count(nb, nw)
		}
		return true
	}
	return false
}

func caretTapPoint(inputBounds deviceui.Rect, fallback *image.Point) *image.Point {
	if inputBounds.Valid() {
		w := inputBounds.Right - inputBounds.Left
		offset := min(60, max(16, w/4))
		pt := image.Pt(inputBounds.Left+offset, (inputBounds.Top+inputBounds.Bottom)/2)
		return &pt
	}
	return fallback
}

func newFillAccessibilityUnavailableError() *deviceui.ActionError {
	ae := deviceui.NewActionError(
		deviceui.ErrCodeUnsupportedOperation,
		deviceui.PhasePreflight,
		deviceui.EffectNone,
		"fill blocked: accessibility tree is unavailable or partial, cannot verify whether target field is a password input",
	)
	ae.Retryable = true
	ae.Reason = "accessibility_unavailable"
	return ae
}

// performIOSFillVerified 执行带聚焦等待、非 ASCII 剪贴板/编辑菜单回退和写后校验的模拟器文本填充：
// 绝不在确认文本成功写入前静默返回成功或按下回车（密码框除外，避免触发明文读回）；
// 当无法获取完整无障碍树来确认目标非密码框时 fail-closed 拒绝写入；
// 返回最终识别到的 isPassword 状态供调用方抑制后续 OCR。
func performIOSFillVerified(ctx context.Context, sess simFillSession, opts simFillOptions) (bool, error) {
	if err := ctx.Err(); err != nil {
		return opts.IsPassword, err
	}
	beforeObs, beforeErr := sess.Observe(ctx)
	if !opts.IsPassword && (beforeErr != nil || beforeObs == nil || beforeObs.Partial) {
		return opts.IsPassword, newFillAccessibilityUnavailableError()
	}
	var beforeNode *deviceui.Node
	if opts.Target != nil {
		beforeNode = findEditableContainingPoint(beforeObs, *opts.Target)
		if beforeNode == nil && !opts.TargetByCoord {
			beforeNode = findTrackedEditableNode(beforeObs, opts.Target, deviceui.Rect{})
		}
	} else {
		beforeNode = findTrackedEditableNode(beforeObs, nil, deviceui.Rect{})
	}
	// 仅在未指定点击目标（向当前已聚焦框输入）时读取点击前焦点密码态，避免点击非密码框时被上一个聚焦密码框误伤。
	isPassword := opts.IsPassword ||
		(beforeNode != nil && beforeNode.HasTrait("password")) ||
		(opts.Target == nil && iossim.HasFocusedPasswordField(beforeObs))
	passwordStateUnknown := false
	beforeText := nodeVisibleText(beforeNode)
	var trackedBounds deviceui.Rect
	if beforeNode != nil {
		trackedBounds = beforeNode.Bounds
	}

	copyPasteboardSafe := func(text string) error {
		if opts.OnPasteboardWrite != nil {
			opts.OnPasteboardWrite(text)
		}
		return sess.CopyPasteboard(ctx, text)
	}

	// 若需走剪贴板粘贴（非 ASCII 或含换行），提前写入模拟器剪贴板并同步抑制遥测回声覆写 Mac 剪贴板。
	clipboardPrepared := false
	clipboardUsed := false
	if opts.Text != "" && !canUseFastASCII(opts.Text) {
		if err := copyPasteboardSafe(opts.Text); err != nil {
			return isPassword, fmt.Errorf("copy text to simulator pasteboard: %w", err)
		}
		clipboardPrepared = true
		clipboardUsed = true
	}
	defer func() {
		// 密码框或无法确认非密码框状态且走过剪贴板时，立即清空模拟器剪贴板，防止明文残留或回传到宿主机。
		if (isPassword || passwordStateUnknown) && clipboardUsed {
			clearCtx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
			defer cancel()
			if opts.OnPasteboardWrite != nil {
				opts.OnPasteboardWrite("")
			}
			_ = sess.CopyPasteboard(clearCtx, "")
		}
	}()

	// 1. 点击聚焦目标输入框，并等待第一响应者/软键盘就绪（兼容 Flutter 异步激活输入框）。
	if opts.Target != nil {
		if err := performSimTap(ctx, sess, *opts.Target, opts.Width, opts.Height, 40*time.Millisecond); err != nil {
			return isPassword, err
		}
		if err := sleepCtx(ctx, 200*time.Millisecond); err != nil {
			return isPassword, err
		}
		if !isPassword {
			afterTapObs, afterErr := sess.Observe(ctx)
			if afterErr != nil || afterTapObs == nil || afterTapObs.Partial {
				passwordStateUnknown = true
				return isPassword, newFillAccessibilityUnavailableError()
			}
			if iossim.HasFocusedPasswordField(afterTapObs) {
				isPassword = true
			} else {
				if hit := findEditableContainingPoint(afterTapObs, *opts.Target); hit != nil {
					if hit.HasTrait("password") {
						isPassword = true
					}
					if beforeNode == nil {
						beforeNode = hit
						beforeText = nodeVisibleText(hit)
					}
					trackedBounds = hit.Bounds
				} else if cur := findTrackedEditableNode(afterTapObs, opts.Target, trackedBounds); cur != nil && (cur.HasTrait("focused") || beforeNode != nil) {
					if cur.HasTrait("password") {
						isPassword = true
					}
					if beforeNode == nil {
						beforeNode = cur
						beforeText = nodeVisibleText(cur)
					}
					trackedBounds = cur.Bounds
				}
				// 坐标模式未命中任何可编辑节点且页面存在可编辑树但无焦点时，重拍一次仍无焦点则明确报错。
				if !isPassword && opts.TargetByCoord && beforeNode == nil && !hasFocusedEditable(afterTapObs) && hasAnyEditableNode(afterTapObs) {
					if err := sleepCtx(ctx, 120*time.Millisecond); err != nil {
						return isPassword, err
					}
					retryObs, retryErr := sess.Observe(ctx)
					if retryErr != nil || retryObs == nil || retryObs.Partial {
						passwordStateUnknown = true
						return isPassword, newFillAccessibilityUnavailableError()
					}
					if iossim.HasFocusedPasswordField(retryObs) {
						isPassword = true
					} else if hit := findEditableContainingPoint(retryObs, *opts.Target); hit != nil {
						if hit.HasTrait("password") {
							isPassword = true
						}
						beforeNode = hit
						beforeText = nodeVisibleText(hit)
						trackedBounds = hit.Bounds
					} else if !hasFocusedEditable(retryObs) {
						return isPassword, fmt.Errorf("tap at (%d,%d) did not focus any editable input; use [eN] ref or verify input coordinates", opts.Target.X, opts.Target.Y)
					}
				}
				if !isPassword && !hasFocusedEditable(afterTapObs) {
					// Flutter 等框架不一定暴露 focused trait，多给 100ms 让第一响应者稳定。
					if err := sleepCtx(ctx, 100*time.Millisecond); err != nil {
						return isPassword, err
					}
				}
			}
		}
	}

	readCurrentInput := func() (*deviceui.Observation, *deviceui.Node, string) {
		obs, err := sess.Observe(ctx)
		if err != nil || obs == nil {
			return nil, nil, ""
		}
		node := findTrackedEditableNode(obs, opts.Target, trackedBounds)
		if node != nil && node.Bounds.Valid() {
			trackedBounds = node.Bounds
		}
		return obs, node, nodeVisibleText(node)
	}

	tracked := beforeNode != nil && !isPassword

	// 2. 处理 --clear：非密码框优先 AX 直接整框替换（带精确读回校验）；
	// 其次在已追踪短文本上先将光标移至末尾再逐字退格（避免坐标点在文本中间漏删后半段，也避免在 Flutter/iOS 27.2 上触发 LeftGUI 副作用），
	// 仍未清空再回退 ⌘A + Backspace。
	axReplaced := false
	if opts.ClearFirst {
		if !isPassword && opts.Text != "" && sess.TrySetFocusedAXValue(opts.Text) {
			axReplaced = true
		} else {
			cleared := false
			if tracked && beforeText != "" {
				if n := utf8.RuneCountInString(beforeText); n > 0 && n <= 64 {
					sendKeyChecked := func(usage uint32) error {
						if err := ctx.Err(); err != nil {
							return err
						}
						return sess.Key(usage)
					}
					for range 3 {
						if err := sendKeyChecked(iossim.HIDKeyDownArrow); err != nil {
							return isPassword, err
						}
					}
					for range n {
						if err := sendKeyChecked(iossim.HIDKeyRightArrow); err != nil {
							return isPassword, err
						}
					}
					for range n {
						if err := sendKeyChecked(iossim.HIDKeyBackspace); err != nil {
							return isPassword, err
						}
					}
					if err := sleepCtx(ctx, 80*time.Millisecond); err != nil {
						return isPassword, err
					}
					if obsAfterBS, _, curTxt := readCurrentInput(); obsAfterBS != nil && (curTxt == "" || !strings.Contains(beforeText, curTxt)) {
						cleared = true
					}
				}
			}
			if !cleared {
				if err := ctx.Err(); err != nil {
					return isPassword, err
				}
				if err := sess.KeyChord([]uint32{0xE3}, 0x04); err != nil { // Cmd+A
					return isPassword, err
				}
				if err := sleepCtx(ctx, 60*time.Millisecond); err != nil {
					return isPassword, err
				}
				if err := sess.Key(iossim.HIDKeyBackspace); err != nil {
					return isPassword, err
				}
				if err := sleepCtx(ctx, 80*time.Millisecond); err != nil {
					return isPassword, err
				}
			}
		}
	}

	// 3. 写入文本：纯单行 ASCII 走低延迟 HID；非 ASCII 或含换行走剪贴板 + 编辑菜单/Cmd+V。
	if !axReplaced && opts.Text != "" {
		if err := ctx.Err(); err != nil {
			return isPassword, err
		}
		if canUseFastASCII(opts.Text) {
			usedHID, err := sess.TypeTextFast(opts.Text)
			if err != nil {
				return isPassword, err
			}
			if !usedHID {
				clipboardUsed = true
				if err := pasteWithMenuFallback(ctx, sess, opts, tracked, beforeText, clipboardPrepared, copyPasteboardSafe, &trackedBounds, readCurrentInput); err != nil {
					return isPassword, err
				}
			} else if tracked {
				if err := sleepCtx(ctx, 120*time.Millisecond); err != nil {
					return isPassword, err
				}
				_, _, curTxt := readCurrentInput()
				// 仅确认首轮完全未落字（curTxt 仍等于 beforeText 或清空后仍为空）时重击聚焦重打，避免格式化框重复注入。
				if !verifySimFillResult(beforeText, curTxt, opts.Text, opts.ClearFirst) && opts.Target != nil && (curTxt == beforeText || curTxt == "") {
					if err := performSimTap(ctx, sess, *opts.Target, opts.Width, opts.Height, 40*time.Millisecond); err != nil {
						return isPassword, err
					}
					if err := sleepCtx(ctx, 280*time.Millisecond); err != nil {
						return isPassword, err
					}
					if _, err := sess.TypeTextFast(opts.Text); err != nil {
						return isPassword, err
					}
					if err := sleepCtx(ctx, 120*time.Millisecond); err != nil {
						return isPassword, err
					}
				}
			}
		} else {
			clipboardUsed = true
			if err := pasteWithMenuFallback(ctx, sess, opts, tracked, beforeText, clipboardPrepared, copyPasteboardSafe, &trackedBounds, readCurrentInput); err != nil {
				return isPassword, err
			}
		}
	}

	// 4. 最终写后校验（密码框跳过）：未真正写入（或 --clear 未清空）时直接报错且不按回车，避免触发空白提交。
	if tracked && (opts.Text != "" || opts.ClearFirst) && !axReplaced {
		var finalTxt string
		verified := false
		for attempt := range 4 {
			_, _, finalTxt = readCurrentInput()
			if verifySimFillResult(beforeText, finalTxt, opts.Text, opts.ClearFirst) {
				verified = true
				break
			}
			if attempt < 3 {
				if err := sleepCtx(ctx, 120*time.Millisecond); err != nil {
					return isPassword, err
				}
			}
		}
		if !verified {
			return isPassword, fmt.Errorf("failed to inject text into input field (observed text remained %q); field may not be focused or rejected paste", finalTxt)
		}
	}

	if opts.PressEnter {
		if err := sleepCtx(ctx, 80*time.Millisecond); err != nil {
			return isPassword, err
		}
		return isPassword, sess.Key(iossim.HIDKeyEnter)
	}
	return isPassword, nil
}

// pasteWithMenuFallback 将非 ASCII / UTF-8 文本注入模拟器输入框：
// 1) 写入模拟器剪贴板并等待 pasted 同步；
// 2) 对可追踪输入框优先走 iOS 原生「粘贴 / Paste」编辑菜单，同时自动处理「允许粘贴」系统弹窗；
// 3) 编辑菜单不可用时回退 ⌘V 粘贴。
func pasteWithMenuFallback(
	ctx context.Context,
	sess simFillSession,
	opts simFillOptions,
	tracked bool,
	beforeText string,
	clipboardPrepared bool,
	copyPasteboard func(string) error,
	trackedBounds *deviceui.Rect,
	readCurrentInput func() (*deviceui.Observation, *deviceui.Node, string),
) error {
	if !clipboardPrepared {
		if err := copyPasteboard(opts.Text); err != nil {
			return fmt.Errorf("copy text to simulator pasteboard: %w", err)
		}
		if err := sleepCtx(ctx, 80*time.Millisecond); err != nil {
			return err
		}
	}

	waitForMenuAction := func(bounds deviceui.Rect, labels ...string) (*deviceui.Observation, *deviceui.Node, string, error) {
		var (
			obs    *deviceui.Observation
			curTxt string
		)
		for _, delay := range []time.Duration{150 * time.Millisecond, 180 * time.Millisecond, 220 * time.Millisecond} {
			if err := sleepCtx(ctx, delay); err != nil {
				return obs, nil, curTxt, err
			}
			obs, _, curTxt = readCurrentInput()
			if verifySimFillResult(beforeText, curTxt, opts.Text, opts.ClearFirst) {
				return obs, nil, curTxt, nil
			}
			if btn := findEditMenuAction(obs, bounds, labels...); btn != nil {
				return obs, btn, curTxt, nil
			}
		}
		return obs, nil, curTxt, nil
	}

	tapPasteButton := func(pasteObs *deviceui.Observation, pasteBtn *deviceui.Node) error {
		pw, ph := obsTapDims(pasteObs, opts)
		if err := performSimTap(ctx, sess, pasteBtn.Bounds.Center(), pw, ph, 40*time.Millisecond); err != nil {
			return err
		}
		allowObs, allowBtn, curTxt, err := waitForMenuAction(deviceui.Rect{}, "允许粘贴", "Allow Paste")
		if err != nil {
			return err
		}
		if verifySimFillResult(beforeText, curTxt, opts.Text, opts.ClearFirst) {
			return nil
		}
		if allowBtn != nil {
			aw, ah := obsTapDims(allowObs, opts)
			if err := performSimTap(ctx, sess, allowBtn.Bounds.Center(), aw, ah, 40*time.Millisecond); err != nil {
				return err
			}
			if err := sleepCtx(ctx, 180*time.Millisecond); err != nil {
				return err
			}
		}
		return nil
	}

	// 对可追踪输入框（含 Flutter 与 UIKit）：优先走 iOS 原生「粘贴 / Paste」编辑菜单，
	// 避免先发 ⌘V（LeftGUI 0xE3）污染 iOS 27.2 模拟器的硬件键盘/菜单交互状态导致后续点击菜单失效。
	if tracked {
		obs, _, curTxt := readCurrentInput()
		if verifySimFillResult(beforeText, curTxt, opts.Text, opts.ClearFirst) {
			return nil
		}
		pasteBtn := findEditMenuAction(obs, *trackedBounds, "粘贴", "Paste")
		menuPt := caretTapPoint(*trackedBounds, opts.Target)
		if pasteBtn == nil && menuPt != nil {
			mw, mh := obsTapDims(obs, opts)
			if err := performSimTap(ctx, sess, *menuPt, mw, mh, 40*time.Millisecond); err != nil {
				return err
			}
			var err error
			obs, pasteBtn, curTxt, err = waitForMenuAction(*trackedBounds, "粘贴", "Paste")
			if err != nil {
				return err
			}
			if verifySimFillResult(beforeText, curTxt, opts.Text, opts.ClearFirst) {
				return nil
			}
		}
		if pasteBtn == nil && menuPt != nil {
			mw, mh := obsTapDims(obs, opts)
			if err := performSimTap(ctx, sess, *menuPt, mw, mh, 650*time.Millisecond); err != nil {
				return err
			}
			var err error
			obs, pasteBtn, curTxt, err = waitForMenuAction(*trackedBounds, "粘贴", "Paste")
			if err != nil {
				return err
			}
			if verifySimFillResult(beforeText, curTxt, opts.Text, opts.ClearFirst) {
				return nil
			}
		}
		if pasteBtn != nil {
			if err := tapPasteButton(obs, pasteBtn); err != nil {
				return err
			}
			obs, _, curTxt = readCurrentInput()
			if verifySimFillResult(beforeText, curTxt, opts.Text, opts.ClearFirst) {
				return nil
			}
		}
		if allowBtn := findEditMenuAction(obs, deviceui.Rect{}, "允许粘贴", "Allow Paste"); allowBtn != nil {
			aw, ah := obsTapDims(obs, opts)
			if err := performSimTap(ctx, sess, allowBtn.Bounds.Center(), aw, ah, 40*time.Millisecond); err != nil {
				return err
			}
			if err := sleepCtx(ctx, 180*time.Millisecond); err != nil {
				return err
			}
			_, _, curTxt = readCurrentInput()
			if verifySimFillResult(beforeText, curTxt, opts.Text, opts.ClearFirst) {
				return nil
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	// 编辑菜单不可用（如禁用原生菜单的自定义控件、密码框或无 AX 树画布）时，回退 ⌘V 粘贴。
	if err := sess.KeyChord([]uint32{0xE3}, 0x19); err != nil {
		return err
	}
	if err := sleepCtx(ctx, 160*time.Millisecond); err != nil {
		return err
	}
	if !tracked {
		return nil
	}
	obs, _, curTxt := readCurrentInput()
	if verifySimFillResult(beforeText, curTxt, opts.Text, opts.ClearFirst) {
		return nil
	}
	if allowBtn := findEditMenuAction(obs, deviceui.Rect{}, "允许粘贴", "Allow Paste"); allowBtn != nil {
		aw, ah := obsTapDims(obs, opts)
		if err := performSimTap(ctx, sess, allowBtn.Bounds.Center(), aw, ah, 40*time.Millisecond); err != nil {
			return err
		}
		if err := sleepCtx(ctx, 180*time.Millisecond); err != nil {
			return err
		}
	}
	return nil
}
