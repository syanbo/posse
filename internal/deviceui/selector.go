package deviceui

import (
	"fmt"
	"strings"
)

// SelectOptions 描述统一选择器匹配与乐观锁选项。
type SelectOptions struct {
	Condition     Condition
	Strict        bool
	Index         int
	HasIndex      bool
	AllowDisabled bool
	IfTag         string
}

// SelectResult 描述选择器命中的目标节点与歧义/禁用等非致命告警。
type SelectResult struct {
	Node           Node
	Ambiguous      bool
	CandidateCount int
	CandidateRefs  []string
	Candidates     []CandidateSummary
	Warnings       []string
}

// ValidateIfTag 校验整页乐观锁 Tag，对不完整快照与 OCR 快照明确拒绝。
func ValidateIfTag(obs *Observation, ifTag string) error {
	want := strings.ToLower(strings.TrimSpace(ifTag))
	if want == "" {
		return nil
	}
	if len(want) != 16 {
		return NewActionError(ErrCodeUnsupportedOperation, PhasePreflight, EffectNone, "invalid if-tag format; expected 16-character lowercase hex tag from observe")
	}
	for i := 0; i < len(want); i++ {
		c := want[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return NewActionError(ErrCodeUnsupportedOperation, PhasePreflight, EffectNone, "invalid if-tag format; expected 16-character lowercase hex tag from observe")
		}
	}
	if obs == nil || obs.Partial {
		return NewActionError(ErrCodeIncompleteSnapshot, PhasePreflight, EffectNone, "cannot guard action with if-tag on a partial UI snapshot")
	}
	if HasOCRSource(obs) {
		return NewActionError(ErrCodeUnsupportedOperation, PhasePreflight, EffectNone, "if-tag is not supported on OCR-derived snapshots")
	}
	cur := obs.Tag
	if cur == "" {
		cur = ContentTag(obs)
	}
	if cur == "" || cur != want {
		return NewActionError(ErrCodeSnapshotChanged, PhasePreflight, EffectNone, fmt.Sprintf("page tag changed (expected %s, got %s); run observe again", want, cur))
	}
	return nil
}

// Select 在完整观察树上执行分层精确/模糊匹配与确定性消歧：
//  1. 仅在胜出层级内计数与消歧（精确 Nodes → 精确 AllNodes → 模糊 Nodes → 模糊 AllNodes）；
//  2. 剔除零面积节点；存在非遮挡候选时剔除 occluded；存在启用候选时剔除 disabled；
//  3. 未显式传 --index 时，优先保留“有效可点击”节点（自身 clickable 或中心落在非全屏 clickable 父节点矩形内）；
//  4. 非 strict 模式下多命中取首个并附 ambiguous 告警，strict 模式下直接报 ambiguous_selector / element_disabled。
func Select(obs *Observation, opts SelectOptions) (SelectResult, error) {
	if err := opts.Condition.Validate(); err != nil {
		return SelectResult{}, NewActionError(ErrCodeUnsupportedOperation, PhasePreflight, EffectNone, err.Error())
	}
	if err := ValidateIfTag(obs, opts.IfTag); err != nil {
		return SelectResult{}, err
	}
	if obs == nil {
		return SelectResult{}, NewActionError(ErrCodeElementNotFound, PhasePreflight, EffectNone, "missing UI observation")
	}
	if opts.Strict && obs.Partial {
		return SelectResult{}, NewActionError(ErrCodeIncompleteSnapshot, PhasePreflight, EffectNone, "cannot establish a unique strict match on a partial UI snapshot")
	}

	raw := collectWinningLayer(obs, opts.Condition)
	if len(raw) == 0 {
		return SelectResult{}, NewActionError(ErrCodeElementNotFound, PhasePreflight, EffectNone, "no UI element matched selector")
	}

	cands := disambiguateCandidates(obs, raw, opts.HasIndex)
	if len(cands) == 0 {
		return SelectResult{}, NewActionError(ErrCodeElementNotFound, PhasePreflight, EffectNone, "no usable UI element matched selector")
	}

	idx := 0
	if opts.HasIndex {
		if opts.Index < 0 || opts.Index >= len(cands) {
			return SelectResult{}, NewActionError(ErrCodeElementNotFound, PhasePreflight, EffectNone, fmt.Sprintf("selector matched %d element(s), but index=%d is out of range", len(cands), opts.Index))
		}
		idx = opts.Index
	} else if len(cands) > 1 && opts.Strict {
		ae := NewActionError(ErrCodeAmbiguousSelector, PhasePreflight, EffectNone, fmt.Sprintf("selector matched %d elements; narrow the selector or specify --index", len(cands)))
		ae.Candidates = summarizeCandidates(obs, cands, 6)
		return SelectResult{}, ae
	}

	chosen := cands[idx]
	res := SelectResult{
		Node:           chosen,
		CandidateCount: len(cands),
	}
	if !opts.HasIndex && len(cands) > 1 {
		res.Ambiguous = true
		res.Candidates = summarizeCandidates(obs, cands, 6)
		for _, c := range res.Candidates {
			if c.Ref != "" {
				res.CandidateRefs = append(res.CandidateRefs, c.Ref)
			}
		}
		res.Warnings = append(res.Warnings, "ambiguous_selector")
	}

	if chosen.HasTrait("disabled") {
		if opts.Strict && !opts.AllowDisabled {
			return SelectResult{}, NewActionError(ErrCodeElementDisabled, PhasePreflight, EffectNone, "selected UI element is disabled; pass --allow-disabled to force")
		}
		res.Warnings = append(res.Warnings, "element_disabled")
	}
	return res, nil
}

// VerifyRefTarget 对基于旧快照 [eN] ref 的点击做写前目标节点复核：
// 要求新树中按 nodeIdentityKey 仍存在同一节点且边界偏移在 tolPx 内，防止列表滚动或弹窗覆盖后点错目标。
func VerifyRefTarget(prev Node, cur *Observation, tolPx int) (Node, error) {
	if cur == nil {
		return Node{}, NewActionError(ErrCodeSnapshotChanged, PhasePreflight, EffectNone, "unable to verify ref target on empty observation")
	}
	if tolPx <= 0 {
		tolPx = DefaultStabilityTolerancePx
	}
	wantKey := nodeIdentityKey(prev)
	bestIdx := -1
	bestDist := 1 << 30
	for i, n := range cur.Nodes {
		if !n.Bounds.Valid() || n.HasTrait("occluded") {
			continue
		}
		if nodeIdentityKey(n) != wantKey {
			continue
		}
		if rectWithinTolerance(prev.Bounds, n.Bounds, tolPx) {
			d := absDelta(prev.Bounds.Left, n.Bounds.Left) + absDelta(prev.Bounds.Top, n.Bounds.Top)
			if d < bestDist {
				bestDist = d
				bestIdx = i
			}
		}
	}
	if bestIdx >= 0 {
		return cur.Nodes[bestIdx], nil
	}
	return Node{}, NewActionError(ErrCodeSnapshotChanged, PhasePreflight, EffectNone, fmt.Sprintf("ref %s target moved or disappeared since last observe; run observe again", prev.Ref))
}

func collectWinningLayer(obs *Observation, cond Condition) []Node {
	collect := func(nodes []Node, fuzzy bool) []Node {
		var out []Node
		for _, n := range nodes {
			if !n.Bounds.Valid() {
				continue
			}
			if !fuzzy {
				if cond.Matches(n, obs.ForegroundPackage) {
					out = append(out, n)
				}
				continue
			}
			if cond.ID != "" && n.ResourceID != cond.ID && n.CompactID(obs.ForegroundPackage) != cond.ID {
				continue
			}
			if cond.Type != "" && !strings.EqualFold(n.Type, cond.Type) && !strings.EqualFold(n.ClassName, cond.Type) {
				continue
			}
			if cond.Trait != "" && !n.HasTrait(cond.Trait) {
				continue
			}
			if cond.Text != "" && !strings.Contains(strings.ToLower(strings.TrimSpace(n.Text)), strings.ToLower(strings.TrimSpace(cond.Text))) {
				continue
			}
			if cond.Label != "" && !strings.Contains(strings.ToLower(strings.TrimSpace(n.Label)), strings.ToLower(strings.TrimSpace(cond.Label))) {
				continue
			}
			out = append(out, n)
		}
		return out
	}

	if matches := collect(obs.Nodes, false); len(matches) > 0 {
		return matches
	}
	if matches := collect(obs.AllNodes, false); len(matches) > 0 {
		return matches
	}
	if cond.Text != "" || cond.Label != "" {
		if matches := collect(obs.Nodes, true); len(matches) > 0 {
			return matches
		}
		if matches := collect(obs.AllNodes, true); len(matches) > 0 {
			return matches
		}
	}
	return nil
}

func disambiguateCandidates(obs *Observation, raw []Node, keepOrder bool) []Node {
	cands := make([]Node, 0, len(raw))
	for _, n := range raw {
		if n.Bounds.Valid() {
			cands = append(cands, n)
		}
	}
	if len(cands) <= 1 {
		return cands
	}
	// 1) 剔除 occluded（若存在未遮挡候选）
	var visible []Node
	for _, n := range cands {
		if !n.HasTrait("occluded") {
			visible = append(visible, n)
		}
	}
	if len(visible) > 0 {
		cands = visible
	}
	if len(cands) <= 1 {
		return cands
	}
	// 2) 剔除 disabled（若存在启用候选）
	var enabled []Node
	for _, n := range cands {
		if !n.HasTrait("disabled") {
			enabled = append(enabled, n)
		}
	}
	if len(enabled) > 0 {
		cands = enabled
	}
	if len(cands) <= 1 || keepOrder {
		return cands
	}
	// 3) 优先有效可点击节点（自身 clickable 或中心落在非全屏 clickable 父容器矩形内）
	var clickable []Node
	for _, n := range cands {
		if isEffectivelyClickable(obs, n) {
			clickable = append(clickable, n)
		}
	}
	if len(clickable) > 0 {
		return clickable
	}
	return cands
}

func isEffectivelyClickable(obs *Observation, n Node) bool {
	if n.HasTrait("clickable") || n.HasTrait("editable") {
		return true
	}
	if obs == nil || len(obs.AllNodes) == 0 {
		return false
	}
	center := n.Bounds.Center()
	screenArea := obs.Width * obs.Height
	for _, anc := range obs.AllNodes {
		if !anc.HasTrait("clickable") || !anc.Bounds.Valid() {
			continue
		}
		// 排除几乎铺满全屏的根容器，避免把普通标题误判为可点击按钮。
		if screenArea > 0 {
			ancArea := (anc.Bounds.Right - anc.Bounds.Left) * (anc.Bounds.Bottom - anc.Bounds.Top)
			if ancArea*10 >= screenArea*8 {
				continue
			}
		}
		if center.X >= anc.Bounds.Left && center.X <= anc.Bounds.Right &&
			center.Y >= anc.Bounds.Top && center.Y <= anc.Bounds.Bottom {
			return true
		}
	}
	return false
}

func summarizeCandidates(obs *Observation, cands []Node, limit int) []CandidateSummary {
	n := len(cands)
	if limit > 0 && n > limit {
		n = limit
	}
	out := make([]CandidateSummary, 0, n)
	for i := 0; i < n; i++ {
		c := cands[i]
		out = append(out, CandidateSummary{
			Ref:    c.Ref,
			Type:   c.Type,
			Text:   c.Text,
			Label:  c.Label,
			ID:     c.CompactID(obs.ForegroundPackage),
			Bounds: c.Bounds,
			Traits: append([]string(nil), c.Traits...),
		})
	}
	return out
}
