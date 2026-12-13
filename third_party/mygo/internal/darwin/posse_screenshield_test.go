//go:build darwin && !ios

package darwin

import (
	"testing"

	"github.com/ebitengine/purego/objc"
)

func TestPosseScreenShieldUsesNonactivatingPanel(t *testing.T) {
	load()
	withPool(func() {
		if objc.GetClass("MyGoScreenShieldWindow") == 0 {
			registerScreenShieldClasses()
		}

		cls := objc.GetClass("MyGoScreenShieldWindow")
		if cls == 0 {
			t.Fatal("MyGoScreenShieldWindow class not registered")
		}
		panelCls := objc.GetClass("NSPanel")
		if got := cls.SuperClass(); got != panelCls {
			t.Fatalf("MyGoScreenShieldWindow superclass = %v, want NSPanel (%v)", got, panelCls)
		}
		if screenShieldStyleMask&styleNonactivatingPanel == 0 {
			t.Fatalf("screenShieldStyleMask = %#x, missing styleNonactivatingPanel (%#x)", screenShieldStyleMask, styleNonactivatingPanel)
		}
		if screenShieldStyleMask&styleTitled != 0 {
			t.Fatalf("screenShieldStyleMask = %#x, must stay borderless (no styleTitled)", screenShieldStyleMask)
		}
	})
}
