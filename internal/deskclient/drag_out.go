package deskclient

import (
	"context"
	"math"
	"time"

	"posse/internal/desk"
)

const (
	dragOutEdgeMargin    = 2.0
	dragOutMinMoveDist   = 6.0
	dragOutMaxProbes     = 3
	dragOutProbeCooldown = 40 * time.Millisecond
)

// DragOutPullRequest 描述 macOS Finder/目标应用兑现 NSFilePromiseProvider 时交给业务层的单条目拉取参数。
type DragOutPullRequest struct {
	BatchID     uint64
	Token       string
	Item        desk.DragSourceItem
	ItemOrdinal int
	BatchCount  int
	DstPath     string
}

// DragOutPullHandler 由上层观看窗实现，负责将单个远端文件/目录安全流式拉取至目标应用指定的 DstPath。
type DragOutPullHandler func(ctx context.Context, req DragOutPullRequest) error

// dragOutTracker 维护纯 Go 边缘拖出触发状态机，杜绝历史拖拽误触发、松手后迟到报价污染与普通窗口拖动误判。
type dragOutTracker struct {
	leftDown    bool
	downX       float64
	downY       float64
	probeCount  int
	lastProbeAt time.Time
	offer       *desk.DragSourceOffer
}

func (t *dragOutTracker) OnLeftDown(x, y float64) {
	t.leftDown = true
	t.downX = x
	t.downY = y
	t.probeCount = 0
	t.lastProbeAt = time.Time{}
	t.offer = nil
}

func (t *dragOutTracker) OnLeftUp() {
	t.leftDown = false
	t.probeCount = 0
	t.lastProbeAt = time.Time{}
	t.offer = nil
}

// SetOffer 仅在左键按住拖动的当前手势期间才装载远端报价；传 nil 时总是清空。
func (t *dragOutTracker) SetOffer(offer *desk.DragSourceOffer) {
	if offer == nil || len(offer.Items) == 0 {
		t.offer = nil
		return
	}
	if !t.leftDown {
		return
	}
	cp := *offer
	cp.Items = append([]desk.DragSourceItem(nil), offer.Items...)
	t.offer = &cp
}

// OnDragged 评估当前鼠标拖动位置是否需要发探测提示，或已越过视图边界可立即启动本机 NSDraggingSession。
func (t *dragOutTracker) OnDragged(x, y, viewW, viewH float64, now time.Time) (wantProbe bool, trigger *desk.DragSourceOffer) {
	if !t.leftDown || viewW <= 0 || viewH <= 0 {
		return false, nil
	}
	outside := x < -dragOutEdgeMargin || x > viewW+dragOutEdgeMargin || y < -dragOutEdgeMargin || y > viewH+dragOutEdgeMargin
	if outside && t.offer != nil && len(t.offer.Items) > 0 {
		out := t.offer
		t.leftDown = false
		t.probeCount = 0
		t.lastProbeAt = time.Time{}
		t.offer = nil
		return false, out
	}
	if t.offer == nil {
		if outside {
			if t.probeCount < dragOutMaxProbes && (t.probeCount == 0 || now.Sub(t.lastProbeAt) >= dragOutProbeCooldown) {
				t.probeCount++
				t.lastProbeAt = now
				return true, nil
			}
			return false, nil
		}
		if t.probeCount == 0 && math.Hypot(x-t.downX, y-t.downY) >= dragOutMinMoveDist {
			t.probeCount = 1
			t.lastProbeAt = now
			return true, nil
		}
	}
	return false, nil
}
