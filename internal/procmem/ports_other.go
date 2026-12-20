//go:build !darwin && !linux

package procmem

// ListeningPorts 在未实现平台返回 nil。
func ListeningPorts(int) []ListeningPort { return nil }

func listeningPortsForPIDs([]int) []ListeningPort { return nil }
