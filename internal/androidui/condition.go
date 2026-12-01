package androidui

import (
	"errors"
	"strings"
)

// Condition 对节点所有非空字段按 AND 精确匹配（用于 wait --present / --absent）。
type Condition struct {
	Text  string `json:"text,omitempty"`
	Label string `json:"label,omitempty"`
	ID    string `json:"id,omitempty"`
	Type  string `json:"type,omitempty"`
	Trait string `json:"trait,omitempty"`
}

func (c Condition) Validate() error {
	if c.Text == "" && c.Label == "" && c.ID == "" && c.Type == "" && c.Trait == "" {
		return errors.New("wait condition must specify at least one of text, label, id, type, or trait")
	}
	return nil
}

func (c Condition) Matches(n Node, foregroundPackage string) bool {
	if c.Text != "" && n.Text != c.Text {
		return false
	}
	if c.Label != "" && n.Label != c.Label {
		return false
	}
	if c.ID != "" && n.ResourceID != c.ID && n.CompactID(foregroundPackage) != c.ID {
		return false
	}
	if c.Type != "" && !strings.EqualFold(n.Type, c.Type) && !strings.EqualFold(n.ClassName, c.Type) {
		return false
	}
	if c.Trait != "" && !n.HasTrait(c.Trait) {
		return false
	}
	return true
}

// HasReadableForegroundContent 判断观察结果是否包含真实前台内容，防止受保护页或空转场页让 absent 误判通过。
func HasReadableForegroundContent(obs *Observation) bool {
	if obs == nil || obs.Protected || len(obs.Nodes) == 0 {
		return false
	}
	for _, n := range obs.Nodes {
		if n.Package == "com.android.systemui" {
			continue
		}
		if n.Text != "" || n.Label != "" || n.ResourceID != "" || n.HasTrait("clickable") || n.HasTrait("editable") {
			return true
		}
	}
	return false
}

// CheckPresent 要求每条条件在完整未截断节点集中至少命中一个节点。
func CheckPresent(obs *Observation, conds []Condition) bool {
	if obs == nil || len(conds) == 0 {
		return false
	}
	for _, c := range conds {
		found := false
		for _, n := range obs.AllNodes {
			if c.Matches(n, obs.ForegroundPackage) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// CheckAbsent 仅在页面内容有效可读且所有条件均未命中时返回 absent=true。
func CheckAbsent(obs *Observation, conds []Condition) (absent bool, readable bool) {
	if !HasReadableForegroundContent(obs) {
		return false, false
	}
	for _, c := range conds {
		for _, n := range obs.AllNodes {
			if c.Matches(n, obs.ForegroundPackage) {
				return false, true
			}
		}
	}
	return true, true
}
