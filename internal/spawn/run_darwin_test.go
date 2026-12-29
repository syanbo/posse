//go:build darwin && !race

package spawn

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"testing"
	"time"

	"posse/internal/procmem"
)

// TestRunPreservesDarwinFootprintReclaim 回归守卫：验证通过 posix_spawn 运行子进程不会把
// 父进程 Go 堆页打成 SM=COW，从而保证释放大块堆内存后 debug.FreeOSMemory() 仍能压低 phys_footprint。
func TestRunPreservesDarwinFootprintReclaim(t *testing.T) {
	const allocBytes = 160 << 20
	buf := make([]byte, allocBytes)
	for i := 0; i < len(buf); i += 4096 {
		buf[i] = 1
	}
	peak := procmem.Footprint(os.Getpid())
	if peak < allocBytes/2 {
		t.Skipf("unexpectedly low peak footprint (%d), skipping reclaim assertion", peak)
	}

	ctx := context.Background()
	cmd := exec.CommandContext(ctx, "/usr/bin/true")
	if err := Run(ctx, cmd); err != nil {
		t.Fatalf("spawn.Run(/usr/bin/true) failed: %v", err)
	}

	runtime.KeepAlive(buf)
	buf = nil
	runtime.GC()
	debug.FreeOSMemory()
	time.Sleep(100 * time.Millisecond)

	after := procmem.Footprint(os.Getpid())
	if peak-after < allocBytes/2 {
		t.Fatalf("expected phys_footprint to drop by at least %d MB after posix_spawn + FreeOSMemory, got peak=%d MB after=%d MB",
			(allocBytes/2)>>20, peak>>20, after>>20)
	}
}
