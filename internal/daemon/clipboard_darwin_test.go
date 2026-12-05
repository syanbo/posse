//go:build darwin

package daemon

import "testing"

func TestDarwinClipboardChangeCountReadOnly(t *testing.T) {
	// 只读探测：不改写用户本机剪贴板，仅验证 purego/objc 在无 NSApplication 的进程中可稳定读取 changeCount。
	c1, ok1 := sysClipboardChangeCount()
	c2, ok2 := sysClipboardChangeCount()
	if !ok1 || !ok2 {
		t.Fatalf("sysClipboardChangeCount unsupported: ok1=%v ok2=%v", ok1, ok2)
	}
	if c1 < 0 || c2 < 0 {
		t.Fatalf("unexpected negative changeCount: c1=%d c2=%d", c1, c2)
	}
}
