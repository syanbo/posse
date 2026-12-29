package deviceui

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const maxXMLBytes = 4 * 1024 * 1024

var boundsRe = regexp.MustCompile(`^\[(-?\d+),(-?\d+)\]\[(-?\d+),(-?\d+)\]$`)

type Rect struct {
	Left   int `json:"left"`
	Top    int `json:"top"`
	Right  int `json:"right"`
	Bottom int `json:"bottom"`
}

func (r Rect) Valid() bool {
	return r.Right > r.Left && r.Bottom > r.Top
}

func (r Rect) Center() image.Point {
	return image.Pt((r.Left+r.Right)/2, (r.Top+r.Bottom)/2)
}

type Node struct {
	Ref        string   `json:"ref,omitempty"`
	Type       string   `json:"type"`
	ClassName  string   `json:"className,omitempty"`
	Text       string   `json:"text,omitempty"`
	Label      string   `json:"label,omitempty"`
	ResourceID string   `json:"id,omitempty"`
	Package    string   `json:"package,omitempty"`
	Bounds     Rect     `json:"bounds"`
	Traits     []string `json:"traits,omitempty"`
}

func (n Node) CompactID(foregroundPackage string) string {
	if n.ResourceID == "" {
		return ""
	}
	if foregroundPackage != "" {
		if rest, ok := strings.CutPrefix(n.ResourceID, foregroundPackage+":id/"); ok && rest != "" {
			return rest
		}
	}
	return n.ResourceID
}

func (n Node) HasTrait(trait string) bool {
	return slices.Contains(n.Traits, trait)
}

type Observation struct {
	SnapshotID        string    `json:"snapshotId,omitempty"`
	Generation        uint64    `json:"generation,omitempty"`
	Tag               string    `json:"tag,omitempty"`
	CapturedAt        time.Time `json:"capturedAt"`
	Source            string    `json:"source"`
	Width             int       `json:"width"`
	Height            int       `json:"height"`
	ForegroundPackage string    `json:"foregroundPackage,omitempty"`
	Protected         bool      `json:"protected"`
	Partial           bool      `json:"partial,omitempty"`
	PartialReason     string    `json:"partialReason,omitempty"`
	Nodes             []Node    `json:"nodes"`
	AllNodes          []Node    `json:"-"`
}

// HasFocusedPasswordField 判断当前无障碍树中是否存在聚焦中的密码输入框，用于熔断 Vision OCR 防明文泄露。
func HasFocusedPasswordField(obs *Observation) bool {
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

// ParseXML 解析 UiAutomation 或 uiautomator dump 输出的 XML 为规范化观察模型，并给有意义节点分配短编号 e1..eN。
func ParseXML(raw []byte, width, height int, source string, protected bool) (*Observation, error) {
	if width <= 0 || height <= 0 {
		return nil, errors.New("invalid Android display dimensions")
	}
	if len(raw) > maxXMLBytes {
		return nil, errors.New("Android UI hierarchy exceeds 4 MiB")
	}
	closing := []byte("</hierarchy>")
	end := bytes.LastIndex(raw, closing)
	if end < 0 {
		return nil, errors.New("malformed Android UI hierarchy XML")
	}
	trimmed := raw[:end+len(closing)]

	dec := xml.NewDecoder(bytes.NewReader(trimmed))
	var (
		foreground    string
		partial       bool
		partialReason string
		sawNode       bool
		allNodes      []Node
	)
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse Android UI hierarchy XML: %w", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch se.Name.Local {
		case "hierarchy":
			for _, attr := range se.Attr {
				switch attr.Name.Local {
				case "active-package":
					if strings.TrimSpace(attr.Value) != "" {
						foreground = strings.TrimSpace(attr.Value)
					}
				case "partial":
					if attr.Value == "true" {
						partial = true
					}
				case "partial-reason":
					if strings.TrimSpace(attr.Value) != "" {
						partialReason = strings.TrimSpace(attr.Value)
					}
				}
			}
		case "node":
			sawNode = true
			if n, ok := parseNodeAttrs(se.Attr, width, height); ok {
				allNodes = append(allNodes, n)
			}
		}
	}
	if !sawNode {
		return nil, errors.New("Android UI hierarchy contains no nodes")
	}
	if foreground == "" {
		for _, n := range allNodes {
			if n.Package != "" && n.Package != "com.android.systemui" {
				foreground = n.Package
				break
			}
		}
		if foreground == "" && len(allNodes) > 0 {
			foreground = allNodes[0].Package
		}
	}

	meaningful := make([]Node, 0, len(allNodes))
	refIdx := 0
	for _, n := range allNodes {
		if !isMeaningful(n) {
			continue
		}
		refIdx++
		n.Ref = fmt.Sprintf("e%d", refIdx)
		meaningful = append(meaningful, n)
	}
	return &Observation{
		CapturedAt:        time.Now().UTC(),
		Source:            source,
		Width:             width,
		Height:            height,
		ForegroundPackage: foreground,
		Protected:         protected,
		Partial:           partial,
		PartialReason:     partialReason,
		Nodes:             meaningful,
		AllNodes:          allNodes,
	}, nil
}

func parseNodeAttrs(attrs []xml.Attr, screenW, screenH int) (Node, bool) {
	var (
		text, desc, resID, cls, pkg, boundsStr                   string
		visible                                                  = true
		enabled                                                  = true
		clickable, longClickable, scrollable, checkable, checked bool
		selected, focused, password, showingHint                 bool
	)
	for _, a := range attrs {
		switch a.Name.Local {
		case "text":
			text = a.Value
		case "content-desc":
			desc = a.Value
		case "resource-id":
			resID = a.Value
		case "class":
			cls = a.Value
		case "package":
			pkg = a.Value
		case "bounds":
			boundsStr = a.Value
		case "visible-to-user":
			if a.Value == "false" {
				visible = false
			}
		case "enabled":
			if a.Value == "false" {
				enabled = false
			}
		case "clickable":
			clickable = a.Value == "true"
		case "long-clickable":
			longClickable = a.Value == "true"
		case "scrollable":
			scrollable = a.Value == "true"
		case "checkable":
			checkable = a.Value == "true"
		case "checked":
			checked = a.Value == "true"
		case "selected":
			selected = a.Value == "true"
		case "focused":
			focused = a.Value == "true"
		case "password":
			password = a.Value == "true"
		case "showing-hint":
			showingHint = a.Value == "true"
		}
	}
	if !visible {
		return Node{}, false
	}
	bounds, ok := parseBounds(boundsStr, screenW, screenH)
	if !ok {
		return Node{}, false
	}
	var traits []string
	if clickable {
		traits = append(traits, "clickable")
	}
	if longClickable {
		traits = append(traits, "longClickable")
	}
	if scrollable {
		traits = append(traits, "scrollable")
	}
	if strings.Contains(cls, "EditText") {
		traits = append(traits, "editable")
	}
	if !enabled {
		traits = append(traits, "disabled")
	}
	if checkable {
		traits = append(traits, "checkable")
	}
	if checked {
		traits = append(traits, "checked")
	}
	if selected {
		traits = append(traits, "selected")
	}
	if focused {
		traits = append(traits, "focused")
	}
	if password {
		// 仅保留设备侧显式标注的占位提示文案；其余来源的密码文本一律兜底清空，保留 Label 供无障碍定位。
		if !showingHint {
			text = ""
		}
		traits = append(traits, "password")
	}
	shortType := shortClassName(cls)
	return Node{
		Type:       shortType,
		ClassName:  cls,
		Text:       text,
		Label:      desc,
		ResourceID: resID,
		Package:    pkg,
		Bounds:     bounds,
		Traits:     traits,
	}, true
}

func parseBounds(s string, screenW, screenH int) (Rect, bool) {
	m := boundsRe.FindStringSubmatch(strings.TrimSpace(s))
	if len(m) != 5 {
		return Rect{}, false
	}
	l, err1 := strconv.Atoi(m[1])
	t, err2 := strconv.Atoi(m[2])
	r, err3 := strconv.Atoi(m[3])
	b, err4 := strconv.Atoi(m[4])
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
		return Rect{}, false
	}
	// 裁剪到屏幕可见范围内，过滤完全离屏或零面积节点。
	l = max(0, min(l, screenW))
	r = max(0, min(r, screenW))
	t = max(0, min(t, screenH))
	b = max(0, min(b, screenH))
	rect := Rect{Left: l, Top: t, Right: r, Bottom: b}
	return rect, rect.Valid()
}

func shortClassName(cls string) string {
	if cls == "" {
		return "Unknown"
	}
	if i := strings.LastIndexByte(cls, '.'); i >= 0 && i+1 < len(cls) {
		return cls[i+1:]
	}
	return cls
}

func isMeaningful(n Node) bool {
	if n.Text != "" || n.Label != "" || n.ResourceID != "" {
		return true
	}
	for _, tr := range n.Traits {
		switch tr {
		case "clickable", "longClickable", "scrollable", "editable", "checkable", "focused":
			return true
		}
	}
	return false
}
