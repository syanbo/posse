//go:build !darwin

package desk

// SystemClipboard 在非 macOS 平台上返回空实现。
func SystemClipboard() ClipboardBackend {
	return noopClipboardBackend{}
}

// SystemClipboardChangeCount 在非 macOS 平台上返回不可用。
func SystemClipboardChangeCount() (int64, bool) {
	return 0, false
}

// SystemClipboardText 在非 macOS 平台上返回不可用。
func SystemClipboardText(int) (string, bool) {
	return "", false
}
