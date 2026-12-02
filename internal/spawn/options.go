package spawn

// Options 控制子进程拉起时的系统授权行为。
type Options struct {
	// Disclaim 在 macOS 上剥离父进程 TCC 授权归属；仅应对拥有独立签名 .app 包的进程开启。
	Disclaim bool
}
