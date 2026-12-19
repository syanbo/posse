package app

import (
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/aibrands"
)

var aiBrandSVGCache sync.Map // map[string]*ui.SVG，按 slug+形态懒解析并常驻缓存

func aiBrandSVG(slug string, color bool) *ui.SVG {
	b, ok := aibrands.Lookup(slug)
	if !ok {
		return nil
	}
	useColor := color && b.HasColor
	key := b.Slug + ":mono"
	if useColor {
		key = b.Slug + ":color"
	}
	if cached, hit := aiBrandSVGCache.Load(key); hit {
		return cached.(*ui.SVG)
	}
	raw, ok := aibrands.SVGBytes(b.Slug, useColor)
	if !ok {
		return nil
	}
	svg, err := ui.ParseSVG(raw)
	if err != nil {
		return nil
	}
	actual, _ := aiBrandSVGCache.LoadOrStore(key, svg)
	return actual.(*ui.SVG)
}

// drawAIBrandModelIcon 绘制模型选择芯片里的 AI 厂商小标：
// 有官方彩色变体时保留原色，纯单色品牌自动跟随 monoColor 适配浅/深色与选中态。
func drawAIBrandModelIcon(slug string, size float32, monoColor s.Color) {
	b, ok := aibrands.Lookup(slug)
	if !ok {
		return
	}
	if b.HasColor {
		if svg := aiBrandSVG(b.Slug, true); svg != nil {
			// 透传 TextColor：像 kimi-color.svg 这类“彩点 + currentColor 主体”的混合彩标
			// 也能自动随浅/深色主题和选中态调整主体文字色。
			ui.Image(svg).Fit(ui.Contain).Style(s.Width(size), s.Height(size), s.TextColor(monoColor), s.NoShrink(true))
			return
		}
	}
	if svg := aiBrandSVG(b.Slug, false); svg != nil {
		styledIcon(svg, size, monoColor)
	}
}
