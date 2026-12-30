//go:build !darwin && !linux

package procmem

// Footprint 在 macOS 之外不可用，返回 0。
func Footprint(pid int) uint64 { return 0 }

// Resident 在 macOS 之外不可用，返回 0。
func Resident(pid int) uint64 { return 0 }

// Parent 在其他平台上不实现。
func Parent(pid int) int { return 0 }

// SessionID 在其他平台上不实现。
func SessionID(pid int) int { return 0 }

// Children 在其他平台上不实现。
func Children(pid int) []int { return nil }

// Args 在其他平台上不实现。
func Args(pid int) []string { return nil }

// ExeArgs 在其他平台上不实现。
func ExeArgs(pid int) (string, []string) { return "", nil }

// Cwd 在其他平台上不实现。
func Cwd(pid int) string { return "" }

// OpenFiles 在其他平台上不实现。
func OpenFiles(pid int) []string { return nil }

// FindByComm 在其他平台上不实现。
func FindByComm(match func(comm string) bool) []int { return nil }
