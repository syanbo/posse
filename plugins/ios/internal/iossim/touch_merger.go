package iossim

import "sync"

// PointerTouchSink 接收合并后的单指或双指触摸事件。
type PointerTouchSink struct {
	Touch    func(action TouchAction, x, y, w, h int) error
	TouchTwo func(action TouchAction, x1, y1, x2, y2, w, h int) error
}

// TouchPointerMerger 将宿主按 PointerID（1 / 2）独立分发的捏合触控流合并为单次双指 TouchTwo，
// 满足 DTUHID（单条 IndigoDigitizerEvent 同带 pointOne/pointTwo）与 Indigo 双指协议的要求。
// 宿主在捏合模式下会先发 pointerID=2 再发 pointerID=1：
//   - p2 的 down/move/up 仅更新缓存，随后到达的 p1 一次性发出完整的 TouchTwo，
//     既消除捏合前的单指 start，也消除双指移动时的半帧重复发送；
//   - 同时兼容外部调用方按 p1 先行、p2 后行的顺序。
type TouchPointerMerger struct {
	mu       sync.Mutex
	p1Active bool
	p1X, p1Y int
	p2Active bool
	p2X, p2Y int
	twoMode  bool
	lastW    int
	lastH    int
}

// Active 返回当前是否仍有任意手指未抬起。
func (m *TouchPointerMerger) Active() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.p1Active || m.p2Active || m.twoMode
}

// Handle 处理单条带 pointerID 的触摸输入（pointerID <= 1 视为第一指，pointerID >= 2 视为第二指）。
func (m *TouchPointerMerger) Handle(pointerID int, action TouchAction, x, y, w, h int, sink PointerTouchSink) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if w > 0 && h > 0 {
		m.lastW, m.lastH = w, h
	}
	if pointerID <= 1 {
		switch action {
		case TouchDown:
			m.p1Active = true
			m.p1X, m.p1Y = x, y
			if m.p2Active {
				m.twoMode = true
				return sink.TouchTwo(TouchDown, m.p1X, m.p1Y, m.p2X, m.p2Y, w, h)
			}
			m.twoMode = false
			return sink.Touch(TouchDown, x, y, w, h)
		case TouchMove:
			m.p1X, m.p1Y = x, y
			if m.twoMode {
				return sink.TouchTwo(TouchMove, m.p1X, m.p1Y, m.p2X, m.p2Y, w, h)
			}
			m.p1Active = true
			return sink.Touch(TouchMove, x, y, w, h)
		case TouchUp:
			m.p1X, m.p1Y = x, y
			wasTwo := m.twoMode
			wasP1 := m.p1Active
			p2x, p2y := m.p2X, m.p2Y
			m.p1Active = false
			m.p2Active = false
			m.twoMode = false
			if wasTwo {
				return sink.TouchTwo(TouchUp, m.p1X, m.p1Y, p2x, p2y, w, h)
			}
			if !wasP1 {
				return nil
			}
			return sink.Touch(TouchUp, x, y, w, h)
		}
		return nil
	}

	// 第二指（pointerID >= 2，宿主 Ctrl+拖拽捏合）
	switch action {
	case TouchDown:
		m.p2Active = true
		m.p2X, m.p2Y = x, y
		if m.p1Active {
			m.twoMode = true
			return sink.TouchTwo(TouchDown, m.p1X, m.p1Y, m.p2X, m.p2Y, w, h)
		}
		return nil
	case TouchMove:
		m.p2X, m.p2Y = x, y
		m.p2Active = true
		if m.twoMode {
			// 在双指模式下 p2 始终紧随/先于 p1 成对到达，仅更新坐标由 p1 统一发帧，避免半帧不一致与帧率翻倍。
			return nil
		}
		if m.p1Active {
			m.twoMode = true
			return sink.TouchTwo(TouchMove, m.p1X, m.p1Y, m.p2X, m.p2Y, w, h)
		}
		return nil
	case TouchUp:
		m.p2X, m.p2Y = x, y
		m.p2Active = false
		if m.twoMode && !m.p1Active {
			m.twoMode = false
			return sink.TouchTwo(TouchUp, m.p1X, m.p1Y, m.p2X, m.p2Y, w, h)
		}
		// 若 p1 仍处于按下态（宿主先发 p2 up 再发 p1 up），留待紧随到达的 p1 up 发出唯一的 TouchTwo(TouchUp)。
		return nil
	}
	return nil
}

// Reset 清空双指缓存状态（如会话关闭或被抢占）。
func (m *TouchPointerMerger) Reset() {
	m.mu.Lock()
	m.p1Active = false
	m.p2Active = false
	m.twoMode = false
	m.mu.Unlock()
}
