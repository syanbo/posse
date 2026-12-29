package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/pprof"

	"posse/internal/procmem"
)

const defaultWindowMemoryLimit = 512 << 20

// applyDefaultWindowMemoryLimit 为桌面窗口设置默认 Go 堆软上限，防止无上限分配峰值叠加长驻运行滚雪球。
// 用户显式设置了 GOMEMLIMIT 时保留用户配置。
func applyDefaultWindowMemoryLimit() {
	if os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	debug.SetMemoryLimit(defaultWindowMemoryLimit)
}

type appMemoryParams struct {
	GC                 bool `json:"gc,omitempty"`
	IncludeHeapProfile bool `json:"includeHeapProfile,omitempty"`
}

type appMemoryResult struct {
	Pid               int    `json:"pid"`
	FootprintKB       int64  `json:"footprintKB"`
	MemoryLimitBytes  int64  `json:"memoryLimitBytes"`
	HeapAllocBytes    uint64 `json:"heapAllocBytes"`
	HeapInuseBytes    uint64 `json:"heapInuseBytes"`
	HeapIdleBytes     uint64 `json:"heapIdleBytes"`
	HeapReleasedBytes uint64 `json:"heapReleasedBytes"`
	HeapSysBytes      uint64 `json:"heapSysBytes"`
	HeapObjects       uint64 `json:"heapObjects"`
	StackInuseBytes   uint64 `json:"stackInuseBytes"`
	NumGC             uint32 `json:"numGC"`
	Goroutines        int    `json:"goroutines"`
	HeapProfileB64    string `json:"heapProfileB64,omitempty"`
}

// ctlMemory 采集桌面窗口进程的 OS phys_footprint 与 Go 运行时堆统计；
// 不在窗口进程内写磁盘，按需返回 gzip 压缩的 heap pprof 供 CLI 落盘分析。
func (a *app) ctlMemory(_ context.Context, raw json.RawMessage) (any, error) {
	var p appMemoryParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
	}
	if p.GC {
		runtime.GC()
		debug.FreeOSMemory()
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	res := appMemoryResult{
		Pid:               os.Getpid(),
		FootprintKB:       int64(procmem.Footprint(os.Getpid()) >> 10),
		MemoryLimitBytes:  debug.SetMemoryLimit(-1),
		HeapAllocBytes:    ms.HeapAlloc,
		HeapInuseBytes:    ms.HeapInuse,
		HeapIdleBytes:     ms.HeapIdle,
		HeapReleasedBytes: ms.HeapReleased,
		HeapSysBytes:      ms.HeapSys,
		HeapObjects:       ms.HeapObjects,
		StackInuseBytes:   ms.StackInuse,
		NumGC:             ms.NumGC,
		Goroutines:        runtime.NumGoroutine(),
	}
	if p.IncludeHeapProfile {
		var buf bytes.Buffer
		if err := pprof.WriteHeapProfile(&buf); err != nil {
			return nil, err
		}
		res.HeapProfileB64 = base64.StdEncoding.EncodeToString(buf.Bytes())
	}
	return res, nil
}
