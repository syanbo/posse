package app

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"

	"posse/internal/aibrands"
)

func TestAIBrandsAllSVGsParseCleanlyInMyGo(t *testing.T) {
	all := aibrands.All()
	if len(all) != 16 {
		t.Fatalf("got %d brands, want 16", len(all))
	}
	for _, b := range all {
		check := func(color bool) {
			svg := aiBrandSVG(b.Slug, color)
			if svg == nil {
				t.Fatalf("aiBrandSVG(%q, color=%v) returned nil", b.Slug, color)
			}
			if unsupported := svg.Unsupported(); len(unsupported) > 0 {
				t.Errorf("brand %q (color=%v) has unsupported SVG features in mygo: %v", b.Slug, color, unsupported)
			}
			w, h := svg.Size()
			if w <= 0 || h <= 0 {
				t.Errorf("brand %q (color=%v) invalid size %vx%v", b.Slug, color, w, h)
			}
		}
		check(false)
		if b.HasColor {
			check(true)
		}
	}
}

func TestAIBrandsMobileAssetsInSync(t *testing.T) {
	mobileDir := filepath.Join("..", "..", "mobile", "assets", "aibrands")
	if _, err := os.Stat(mobileDir); err != nil {
		t.Skipf("mobile assets dir not present: %v", err)
	}
	for _, b := range aibrands.All() {
		variants := []struct {
			color  bool
			suffix string
		}{{false, ""}}
		if b.HasColor {
			variants = append(variants, struct {
				color  bool
				suffix string
			}{true, "-color"})
		}
		for _, v := range variants {
			want, ok := aibrands.SVGBytes(b.Slug, v.color)
			if !ok {
				t.Fatalf("missing embedded SVG %s%s.svg", b.Slug, v.suffix)
			}
			got, err := os.ReadFile(filepath.Join(mobileDir, b.Slug+v.suffix+".svg"))
			if err != nil {
				t.Fatalf("missing mobile SVG %s%s.svg: %v", b.Slug, v.suffix, err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("mobile/assets/aibrands/%s%s.svg drifted from internal/aibrands/assets", b.Slug, v.suffix)
			}
		}
	}
}

func TestAIBrandsRenderInModelChips(t *testing.T) {
	// 验证彩色品牌、单色品牌与无匹配模型芯片在桌面端离屏渲染无 panic 且生成有效像素。
	samples := []struct {
		agent, id, label string
		selected         bool
	}{
		{"opencode", "google-ai-plan/gemini-4-neon", "Gemini 4 Neon", true},
		{"opencode", "opencode/deepseek-v4.1-flash-free", "DeepSeek V4.1 Flash", false},
		{"opencode", "openai/gpt-5.4", "GPT-5.4", false},
		{"codex", "gpt-5.3-codex", "GPT-5.3 Codex", true},
		{"opencode", "ollama/llama4", "Llama 4", false},
		{"", "custom-unknown-model", "Custom", false},
	}
	img := ui.Render(func() {
		ui.Column().Children(func() {
			for _, tc := range samples {
				b, _ := aibrands.MatchModel(tc.agent, tc.id, tc.label)
				drawModelChip(tc.id, tc.label, "", b.Slug, tc.selected, func() {})
			}
		})
	}, 360, 260, 1)
	if img == nil || img.Bounds().Dx() != 360 || img.Bounds().Dy() != 260 {
		t.Fatalf("unexpected render output: %v", img)
	}
}
