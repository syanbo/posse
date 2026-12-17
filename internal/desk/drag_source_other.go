//go:build !darwin

package desk

type noopDragPasteboard struct{}

func SystemDragPasteboard() DragPasteboardBackend {
	return noopDragPasteboard{}
}

func (noopDragPasteboard) ChangeCount() (int64, bool) { return 0, false }
func (noopDragPasteboard) ReadFilePaths() (DragSourceSnapshot, bool) {
	return DragSourceSnapshot{}, false
}
