package iossim

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"posse/internal/deviceui"
)

const minVisibleSliverPx = 8

// RawAXNode 是从 AXPTranslator 读取的单个 iOS 无障碍节点（逻辑点坐标）。
type RawAXNode struct {
	Role       string
	Subrole    string
	Label      string
	Title      string
	Identifier string
	Value      string
	X, Y, W, H float64
	Enabled    bool
	Focused    bool
	Selected   bool
}

// BuildObservation 将 AXPTranslator 抓取的逻辑点节点列表规范化为物理像素 deviceui.Observation。
func BuildObservation(raw []RawAXNode, width, height int, scale float64, foreground string, source string) *deviceui.Observation {
	if scale <= 0 {
		scale = 1
	}
	if source == "" {
		source = "axp-translator"
	}
	all := make([]deviceui.Node, 0, len(raw))
	meaningful := make([]deviceui.Node, 0, len(raw))
	meaningfulAllIdx := make([]int, 0, len(raw))

	for _, r := range raw {
		typ, traits := mapAXRole(r.Role, r.Subrole)
		isPassword := isSecureAXNode(r.Role, r.Subrole)
		if isPassword {
			typ = "input"
			traits = []string{"clickable", "editable", "password"}
		}
		if r.Role == "AXApplication" && foreground == "" {
			if lbl := strings.TrimSpace(r.Label); lbl != "" {
				foreground = lbl
			}
		}
		if r.W <= 0 || r.H <= 0 {
			continue
		}
		left := int(math.Round(r.X * scale))
		top := int(math.Round(r.Y * scale))
		right := int(math.Round((r.X + r.W) * scale))
		bottom := int(math.Round((r.Y + r.H) * scale))
		if width > 0 && height > 0 {
			left = max(0, min(left, width))
			right = max(0, min(right, width))
			top = max(0, min(top, height))
			bottom = max(0, min(bottom, height))
		}
		bounds := deviceui.Rect{Left: left, Top: top, Right: right, Bottom: bottom}
		if !bounds.Valid() {
			continue
		}
		// 过滤屏幕边缘裁切后不足 8px 的极细露边残条（对 scrollable/list 容器豁免）。
		isScrollable := typ == "list"
		if !isScrollable && (bounds.Right-bounds.Left < minVisibleSliverPx || bounds.Bottom-bounds.Top < minVisibleSliverPx) {
			continue
		}

		label := strings.TrimSpace(r.Label)
		title := strings.TrimSpace(r.Title)
		val := strings.TrimSpace(r.Value)
		ident := strings.TrimSpace(r.Identifier)

		var text string
		if isPassword {
			// 密码框严禁回传明文或掩码值，仅保留占位标签与 password trait。
			if label == val {
				label = ""
			}
		} else {
			text = title
			if text == "" {
				text = val
			}
			if text == "" && label != "" {
				text = label
				label = ""
			}
			if label == text {
				label = ""
			}
		}

		if !r.Enabled {
			traits = append(traits, "disabled")
		}
		if r.Focused {
			traits = append(traits, "focused")
		}
		if r.Selected {
			traits = append(traits, "checked")
		}

		node := deviceui.Node{
			Type:       typ,
			ClassName:  r.Role,
			Text:       text,
			Label:      label,
			ResourceID: ident,
			Package:    foreground,
			Bounds:     bounds,
			Traits:     slices.Clip(traits),
		}
		all = append(all, node)
		if isMeaningfulIOSNode(node) {
			meaningful = append(meaningful, node)
			meaningfulAllIdx = append(meaningfulAllIdx, len(all)-1)
		}
	}

	deviceui.MarkOverlappingOccludedNodes(meaningful, all, meaningfulAllIdx, width, height)

	for i := range meaningful {
		meaningful[i].Ref = fmt.Sprintf("e%d", i+1)
	}
	return &deviceui.Observation{
		CapturedAt:        time.Now(),
		Source:            source,
		Width:             width,
		Height:            height,
		ForegroundPackage: foreground,
		Nodes:             meaningful,
		AllNodes:          all,
	}
}

func isSecureAXNode(role, subrole string) bool {
	if role == "AXSecureTextField" || subrole == "AXSecureTextField" {
		return true
	}
	return strings.Contains(strings.ToLower(subrole), "securetextfield")
}

// HasFocusedPasswordField 判断当前无障碍树中是否存在聚焦中的密码输入框，用于熔断 Vision OCR 防明文泄露。
func HasFocusedPasswordField(obs *deviceui.Observation) bool {
	if obs == nil {
		return false
	}
	for _, n := range obs.AllNodes {
		if n.HasTrait("password") && n.HasTrait("focused") {
			return true
		}
	}
	for _, n := range obs.Nodes {
		if n.HasTrait("password") && n.HasTrait("focused") {
			return true
		}
	}
	return false
}

func mapAXRole(role, subrole string) (string, []string) {
	if strings.EqualFold(subrole, "AXSearchField") {
		return "input", []string{"clickable", "editable"}
	}
	switch role {
	case "AXButton", "AXMenuButton", "AXPopUpButton":
		return "button", []string{"clickable"}
	case "AXTextField", "AXTextArea", "AXSearchField", "AXComboBox":
		return "input", []string{"clickable", "editable"}
	case "AXCheckBox", "AXRadioButton", "AXSwitch":
		return "switch", []string{"clickable", "checkable"}
	case "AXLink":
		return "link", []string{"clickable"}
	case "AXTab", "AXRadioGroup":
		return "tab", []string{"clickable"}
	case "AXSlider":
		return "slider", []string{"clickable"}
	case "AXStaticText", "AXHeading":
		return "text", nil
	case "AXImage":
		return "image", nil
	case "AXScrollArea", "AXList", "AXTable", "AXOutline", "AXCollection":
		return "list", []string{"scrollable"}
	case "AXCell", "AXRow":
		return "item", []string{"clickable"}
	default:
		return "view", nil
	}
}

func isMeaningfulIOSNode(n deviceui.Node) bool {
	if n.ClassName == "AXApplication" || n.ClassName == "AXWindow" {
		return false
	}
	if n.Text != "" || n.Label != "" {
		return true
	}
	if n.HasTrait("editable") {
		return true
	}
	if n.HasTrait("clickable") && n.ResourceID != "" {
		return true
	}
	return false
}
