package ui

import "testing"

// TestDragWindowClickKeepsFocus 验证点击纯标题栏拖拽区（含窗口失焦后切回点击）不会清空已有键盘焦点，
// 同时不影响标题栏内可聚焦按钮/输入框的正常点击聚焦。Posse。
func TestDragWindowClickKeepsFocus(t *testing.T) {
	var text, barText string
	var mainFocused, barFocused bool
	tt := NewTester(func(c *Context) {
		Column(c).Fill().Children(func() {
			Row(c).Height(40).DragWindow().Children(func() {
				barIn := TextInputBase(c.Key("bar-in"), &barText).Width(100).Height(28)
				barFocused = barIn.Focused()
				Box(c).Grow(1)
			})
			mainIn := TextInputBase(c.Key("main-in"), &text).Width(200).Height(32).AutoFocus()
			mainFocused = mainIn.Focused()
			Box(c).Grow(1)
		})
	}, 400, 300)
	tt.Frame()
	if !mainFocused {
		t.Fatal("main input did not receive initial AutoFocus")
	}

	// 模拟切到别的窗口后点击标题栏空白拖拽区切回。
	tt.SetFocused(false)
	tt.SetFocused(true)
	tt.ClickAt(260, 20)
	tt.Frame()
	if !mainFocused {
		t.Fatal("clicking DragWindow titlebar cleared keyboard focus")
	}

	// 标题栏里的输入框被点击时仍应正常获得焦点。
	tt.ClickAt(40, 20)
	tt.Frame()
	if !barFocused || mainFocused {
		t.Fatalf("clicking focusable child inside DragWindow failed: barFocused=%v mainFocused=%v", barFocused, mainFocused)
	}

	// 点回主输入框后，再点击普通内容区空白仍按原有语义清焦。
	tt.ClickAt(40, 56)
	tt.Frame()
	if !mainFocused {
		t.Fatal("clicking main input did not refocus it")
	}
	tt.ClickAt(300, 200)
	tt.Frame()
	if mainFocused {
		t.Fatal("clicking ordinary non-DragWindow background should still clear focus")
	}
}
