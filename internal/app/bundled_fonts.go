package app

import (
	_ "embed"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 桌面端内置 Geist（UI 400/500/600）与 Geist Mono（等宽 400/500/600），与手机端统一气质且合计仅 ~810 KB。
// 仅在桌面窗口启动或测试路径通过 registerBundledFonts() 按需注册，常驻 daemon 进程绝不调用，守住常驻内存红线。
var (
	//go:embed assets/fonts/Geist-Regular.ttf
	geistRegularTTF []byte
	//go:embed assets/fonts/Geist-Medium.ttf
	geistMediumTTF []byte
	//go:embed assets/fonts/Geist-SemiBold.ttf
	geistSemiBoldTTF []byte
	//go:embed assets/fonts/GeistMono-Regular.ttf
	geistMonoRegularTTF []byte
	//go:embed assets/fonts/GeistMono-Medium.ttf
	geistMonoMediumTTF []byte
	//go:embed assets/fonts/GeistMono-SemiBold.ttf
	geistMonoSemiBoldTTF []byte
)

const (
	bundledUIFontName   = "Geist"
	bundledMonoFontName = "Geist Mono"
	// defaultUIFontFamily 英文与数字使用内置 Geist，中文无缝回退 macOS 原生苹方，免去数十 MB CJK 字库负担。
	defaultUIFontFamily = bundledUIFontName + ", PingFang SC, sans-serif"

	uiFontChoiceGeist  = ""
	uiFontChoiceSystem = "system"
)

var (
	bundledFontsOnce sync.Once
	uiFontFamily     = defaultUIFontFamily
)

// registerBundledFonts 幂等注册桌面端内置的 Geist 与 Geist Mono 字体（各含 400/500/600 三档字重）。
func registerBundledFonts() {
	bundledFontsOnce.Do(func() {
		for _, f := range []struct {
			data   []byte
			family string
		}{
			{geistRegularTTF, bundledUIFontName},
			{geistMediumTTF, bundledUIFontName},
			{geistSemiBoldTTF, bundledUIFontName},
			{geistMonoRegularTTF, bundledMonoFontName},
			{geistMonoMediumTTF, bundledMonoFontName},
			{geistMonoSemiBoldTTF, bundledMonoFontName},
		} {
			_ = ui.RegisterFont(f.data, f.family)
		}
	})
}

// setUIFont 切换界面字体模式：""（默认）启用内置 Geist + PingFang SC，"system" 退回系统原生字体。
func setUIFont(choice string) {
	if choice == uiFontChoiceSystem {
		uiFontFamily = ""
		return
	}
	registerBundledFonts()
	uiFontFamily = defaultUIFontFamily
}

// withUIFont 给脱离组件树的 ui.ShapeText / ui.ShapeRichText 补上当前界面字体，避免排版测量与组件树 Theme.Font 失配。
func withUIFont(attr style.Attr) style.Attr {
	if uiFontFamily == "" {
		return attr
	}
	return style.Of(style.Font(uiFontFamily), attr)
}
