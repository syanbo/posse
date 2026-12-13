//go:build darwin && !ios

package darwin

import (
	"testing"
	"time"

	"github.com/ebitengine/purego/objc"

	"github.com/egoist/mygo/internal/platform"
)

func TestPosseAccessSecondaryWindowAndOffscreenHitTest(t *testing.T) {
	load()
	loadAccess()
	withPool(func() {
		if objc.GetClass("MyGoAccessibilityElement") == 0 {
			registerAccessClass()
		}
		b := &Backend{
			byNSWindow: map[id]*window{},
			byAccess:   map[id]*accessElement{},
		}
		prev := theBackend
		theBackend = b
		defer func() { theBackend = prev }()

		win1 := msgInitWindow(send(class("NSWindow"), "alloc"), sel("initWithContentRect:styleMask:backing:defer:"),
			NSRect{Size: NSSize{200, 200}}, styleTitled, nsBackingStoreBuffered, false)
		defer release(win1)
		win2 := msgInitWindow(send(class("NSWindow"), "alloc"), sel("initWithContentRect:styleMask:backing:defer:"),
			NSRect{Origin: NSPoint{100, 100}, Size: NSSize{200, 200}}, styleTitled, nsBackingStoreBuffered, false)
		defer release(win2)
		view2 := msgInitRect(send(class("NSView"), "alloc"), sel("initWithFrame:"), NSRect{Size: NSSize{200, 200}})
		defer release(view2)
		send(win2, "setContentView:", uintptr(view2))

		w2 := &window{b: b, win: win2}
		s2 := &surface{
			w:           w2,
			view:        view2,
			accessOn:    true,
			accessAsked: time.Now(),
		}
		w2.surface = s2
		defer s2.destroyAccess()

		tree := &platform.AccessTree{
			Nodes: []platform.AccessNode{
				{
					ID:     1,
					Parent: -1,
					Role:   platform.RoleGroup,
					Label:  "root",
					Bounds: platform.RectF{X: 0, Y: 0, W: 200, H: 200},
				},
				{
					ID:     2,
					Parent: 0,
					Role:   platform.RoleButton,
					Label:  "visible",
					Bounds: platform.RectF{X: 10, Y: 10, W: 80, H: 30},
				},
				{
					ID:     3,
					Parent: 0,
					Role:   platform.RoleButton,
					Label:  "offscreen",
					States: platform.AccessOffscreen,
					Bounds: platform.RectF{X: 10, Y: 10, W: 80, H: 30},
				},
			},
		}
		s2.UpdateAccessibility(tree)

		topEl := s2.elements[1]
		childEl := s2.elements[2]
		if topEl == nil || childEl == nil {
			t.Fatalf("expected accessibility elements to be created: top=%v child=%v", topEl, childEl)
		}

		if got := send(topEl.obj, "accessibilityAttributeValue:", uintptr(nsString("AXParent"))); got != win2 {
			t.Errorf("topEl AXParent = %#x, want win2 (%#x)", got, win2)
		}
		if got := send(topEl.obj, "accessibilityAttributeValue:", uintptr(nsString("AXWindow"))); got != win2 {
			t.Errorf("topEl AXWindow = %#x, want win2 (%#x)", got, win2)
		}
		if got := send(topEl.obj, "accessibilityAttributeValue:", uintptr(nsString("AXTopLevelUIElement"))); got != win2 {
			t.Errorf("topEl AXTopLevelUIElement = %#x, want win2 (%#x)", got, win2)
		}

		if got := send(childEl.obj, "accessibilityAttributeValue:", uintptr(nsString("AXParent"))); got != topEl.obj {
			t.Errorf("childEl AXParent = %#x, want topEl (%#x)", got, topEl.obj)
		}
		if got := send(childEl.obj, "accessibilityAttributeValue:", uintptr(nsString("AXWindow"))); got != win2 {
			t.Errorf("childEl AXWindow = %#x, want win2 (%#x)", got, win2)
		}
		if got := send(childEl.obj, "accessibilityAttributeValue:", uintptr(nsString("AXTopLevelUIElement"))); got != win2 {
			t.Errorf("childEl AXTopLevelUIElement = %#x, want win2 (%#x)", got, win2)
		}

		// Hit test at (20, 20) overlaps both visible node 2 and later offscreen node 3:
		// accessAt must skip offscreen node 3 and return visible node 2.
		if got := s2.accessAt(20, 20); got != childEl.obj {
			t.Errorf("accessAt(20, 20) = %#x, want visible childEl (%#x)", got, childEl.obj)
		}
	})
}
