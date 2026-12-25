//go:build !darwin

package daemon

import (
	"os"
	"strconv"
	"strings"
)

// systemPTYLimit 在非 macOS 平台上尝试读取 /proc/sys/kernel/pty/max，不可用时返回 false。
func systemPTYLimit() (int, bool) {
	raw, err := os.ReadFile("/proc/sys/kernel/pty/max")
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}
