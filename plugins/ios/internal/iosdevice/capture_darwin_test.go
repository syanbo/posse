//go:build darwin

package iosdevice

import (
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"unsafe"
)

func TestEnsureScreenCaptureEnabledPrimesDALBeforeCMIO(t *testing.T) {
	var (
		mu       sync.Mutex
		order    []string
		attempts atomic.Int32
	)
	a := &avCaptureAPI{
		primeDAL: func() {
			mu.Lock()
			order = append(order, "primeDAL")
			mu.Unlock()
		},
		cmioSetProp: func(obj uint32, addr *cmioPropertyAddress, _ uint32, _ unsafe.Pointer, size uint32, data unsafe.Pointer) int32 {
			if obj != 1 || addr == nil || addr.Selector != 0x79657320 || addr.Scope != 0x676C6F62 || addr.Element != 0 {
				t.Errorf("unexpected CMIO property address: obj=%d addr=%+v", obj, addr)
			}
			if size != 4 || data == nil || *(*uint32)(data) != 1 {
				t.Errorf("unexpected CMIO property payload: size=%d", size)
			}
			mu.Lock()
			order = append(order, "cmioSetProp")
			mu.Unlock()
			if attempts.Add(1) == 1 {
				return -1 // 首次模拟瞬态错误，验证允许重试
			}
			return 0
		},
	}

	if err := a.ensureScreenCaptureEnabled(); err == nil {
		t.Fatal("expected first ensureScreenCaptureEnabled call to fail")
	}

	// 并发重试：必须串行化，且成功后后续调用不再重复触发 primeDAL 或 cmioSetProp。
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- a.ensureScreenCaptureEnabled()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent ensureScreenCaptureEnabled failed: %v", err)
		}
	}

	want := []string{"primeDAL", "cmioSetProp", "primeDAL", "cmioSetProp"}
	if !slices.Equal(order, want) {
		t.Fatalf("call order = %v, want %v", order, want)
	}
}
