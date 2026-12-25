//go:build darwin

package daemon

import "golang.org/x/sys/unix"

// systemPTYLimit 通过 macOS sysctl kern.tty.ptmx_max 读取系统伪终端上限。
func systemPTYLimit() (int, bool) {
	v, err := unix.SysctlUint32("kern.tty.ptmx_max")
	if err != nil || v == 0 {
		return 0, false
	}
	return int(v), true
}
