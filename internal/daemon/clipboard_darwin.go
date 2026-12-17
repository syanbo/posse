//go:build darwin

package daemon

import "posse/internal/desk"

// sysClipboardChangeCount 委托 internal/desk 共用进程唯一的 NSPasteboard 绑定与互斥锁。
func sysClipboardChangeCount() (int64, bool) {
	return desk.SystemClipboardChangeCount()
}

// sysClipboardText 委托 internal/desk 共用进程唯一的 NSPasteboard 绑定与互斥锁读取 UTF-8 纯文本。
func sysClipboardText(maxBytes int) (string, bool) {
	return desk.SystemClipboardText(maxBytes)
}
