//go:build !darwin

package daemon

func sysClipboardChangeCount() (int64, bool) { return 0, false }

func sysClipboardText(int) (string, bool) { return "", false }
