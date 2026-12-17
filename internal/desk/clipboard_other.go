//go:build !darwin

package desk

// SystemClipboard 在非 macOS 平台上返回空实现。
func SystemClipboard() ClipboardBackend {
	return noopClipboardBackend{}
}
