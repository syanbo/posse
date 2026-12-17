//go:build darwin

package remote

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

const (
	kDNSServiceFlagsMoreComing uint32 = 0x1
	kDNSServiceFlagsAdd        uint32 = 0x2
	kDNSServiceErrNoError      int32  = 0
)

var (
	dnssdOnce sync.Once
	dnssdErr  error

	fnDNSServiceRegister      func(sdRef *uintptr, flags uint32, ifIdx uint32, name, regtype, domain, host *byte, portBE uint16, txtLen uint16, txtRecord unsafe.Pointer, cb uintptr, ctx uintptr) int32
	fnDNSServiceBrowse        func(sdRef *uintptr, flags uint32, ifIdx uint32, regtype, domain *byte, cb uintptr, ctx uintptr) int32
	fnDNSServiceResolve       func(sdRef *uintptr, flags uint32, ifIdx uint32, name, regtype, domain *byte, cb uintptr, ctx uintptr) int32
	fnDNSServiceRefSockFD     func(sdRef uintptr) int32
	fnDNSServiceProcessResult func(sdRef uintptr) int32
	fnDNSServiceRefDeallocate func(sdRef uintptr)
	fnDNSSDCStrlen            func(s uintptr) uintptr
	fnDNSSDMemcpy             func(dst unsafe.Pointer, src uintptr, n uintptr) uintptr

	mdnsBrowseCallback  uintptr
	mdnsResolveCallback uintptr

	mdnsHandleSeq atomic.Uintptr
	mdnsHandleMu  sync.Mutex
	mdnsHandles   = map[uintptr]any{}
)

func initDNSSD() error {
	dnssdOnce.Do(func() {
		lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			dnssdErr = err
			return
		}
		purego.RegisterLibFunc(&fnDNSServiceRegister, lib, "DNSServiceRegister")
		purego.RegisterLibFunc(&fnDNSServiceBrowse, lib, "DNSServiceBrowse")
		purego.RegisterLibFunc(&fnDNSServiceResolve, lib, "DNSServiceResolve")
		purego.RegisterLibFunc(&fnDNSServiceRefSockFD, lib, "DNSServiceRefSockFD")
		purego.RegisterLibFunc(&fnDNSServiceProcessResult, lib, "DNSServiceProcessResult")
		purego.RegisterLibFunc(&fnDNSServiceRefDeallocate, lib, "DNSServiceRefDeallocate")
		purego.RegisterLibFunc(&fnDNSSDCStrlen, lib, "strlen")
		purego.RegisterLibFunc(&fnDNSSDMemcpy, lib, "memcpy")

		mdnsBrowseCallback = purego.NewCallback(func(sdRef uintptr, flags uint32, ifIdx uint32, errCode int32, namePtr, regtypePtr, domainPtr, ctxHandle uintptr) {
			mdnsHandleMu.Lock()
			st, _ := mdnsHandles[ctxHandle].(*mdnsBrowseState)
			mdnsHandleMu.Unlock()
			if st == nil || errCode != kDNSServiceErrNoError {
				return
			}
			if flags&kDNSServiceFlagsAdd == 0 {
				return
			}
			name := cStringFromPtr(namePtr)
			regtype := cStringFromPtr(regtypePtr)
			domain := cStringFromPtr(domainPtr)
			if name == "" || regtype == "" || domain == "" {
				return
			}
			st.add(mdnsBrowseItem{
				ifIdx:   ifIdx,
				name:    name,
				regtype: regtype,
				domain:  domain,
			}, flags&kDNSServiceFlagsMoreComing != 0)
		})

		mdnsResolveCallback = purego.NewCallback(func(sdRef uintptr, flags uint32, ifIdx uint32, errCode int32, fullnamePtr, hosttargetPtr uintptr, portBE uint16, txtLen uint16, txtPtr uintptr, ctxHandle uintptr) {
			mdnsHandleMu.Lock()
			st, _ := mdnsHandles[ctxHandle].(*mdnsResolveState)
			mdnsHandleMu.Unlock()
			if st == nil {
				return
			}
			if errCode != kDNSServiceErrNoError {
				st.finish(mdnsResolveResult{err: fmt.Errorf("DNSServiceResolve error %d", errCode)})
				return
			}
			host := cStringFromPtr(hosttargetPtr)
			txtRaw := copyBytesFromPtr(txtPtr, int(txtLen))
			var pb [2]byte
			binary.LittleEndian.PutUint16(pb[:], portBE)
			port := int(binary.BigEndian.Uint16(pb[:]))
			st.finish(mdnsResolveResult{
				host: host,
				port: port,
				txt:  parseMDNSTXT(txtRaw),
			})
		})
	})
	return dnssdErr
}

func cStringPtr(s string) (*byte, []byte) {
	b := append([]byte(s), 0)
	return &b[0], b
}

func cStringFromPtr(ptr uintptr) string {
	if ptr == 0 {
		return ""
	}
	n := fnDNSSDCStrlen(ptr)
	if n == 0 || n > 4096 {
		return ""
	}
	buf := make([]byte, n)
	fnDNSSDMemcpy(unsafe.Pointer(&buf[0]), ptr, n)
	return string(buf)
}

func copyBytesFromPtr(ptr uintptr, n int) []byte {
	if ptr == 0 || n <= 0 || n > 65535 {
		return nil
	}
	buf := make([]byte, n)
	fnDNSSDMemcpy(unsafe.Pointer(&buf[0]), ptr, uintptr(n))
	return buf
}

func htons(v uint16) uint16 {
	var b [2]byte
	binary.BigEndian.PutUint16(b[:], v)
	return binary.LittleEndian.Uint16(b[:])
}

func registerMDNSHandle(v any) uintptr {
	h := mdnsHandleSeq.Add(1)
	mdnsHandleMu.Lock()
	mdnsHandles[h] = v
	mdnsHandleMu.Unlock()
	return h
}

func unregisterMDNSHandle(h uintptr) {
	mdnsHandleMu.Lock()
	delete(mdnsHandles, h)
	mdnsHandleMu.Unlock()
}

type darwinMDNSAdvertiser struct {
	anonID string
	stop   chan struct{}
	done   chan struct{}
	once   sync.Once
}

func (a *darwinMDNSAdvertiser) AnonID() string { return a.anonID }

func (a *darwinMDNSAdvertiser) Close() error {
	a.once.Do(func() {
		close(a.stop)
		<-a.done
	})
	return nil
}

func startMDNSAdvertiser(port int, anonID string) (MDNSAdvertiser, error) {
	if err := initDNSSD(); err != nil {
		return nil, err
	}
	namePtr, nameKeep := cStringPtr("posse-" + anonID)
	typePtr, typeKeep := cStringPtr(MDNSServiceType)
	txt := encodeMDNSTXT(anonID)

	var ref uintptr
	rc := fnDNSServiceRegister(
		&ref,
		0,
		0,
		namePtr,
		typePtr,
		nil,
		nil,
		htons(uint16(port)),
		uint16(len(txt)),
		unsafe.Pointer(&txt[0]),
		0,
		0,
	)
	// 保活传给 C 层的切片直到同步注册调用返回（runtime.KeepAlive 避免编译器优化掉保活）
	runtime.KeepAlive(nameKeep)
	runtime.KeepAlive(typeKeep)
	runtime.KeepAlive(txt)
	if rc != kDNSServiceErrNoError || ref == 0 {
		return nil, fmt.Errorf("mdns: DNSServiceRegister failed (%d)", rc)
	}

	adv := &darwinMDNSAdvertiser{
		anonID: anonID,
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	go func() {
		defer close(adv.done)
		defer fnDNSServiceRefDeallocate(ref)
		fd := fnDNSServiceRefSockFD(ref)
		if fd < 0 {
			<-adv.stop
			return
		}
		for {
			select {
			case <-adv.stop:
				return
			default:
			}
			fds := []unix.PollFd{{Fd: fd, Events: unix.POLLIN}}
			n, err := unix.Poll(fds, 50)
			if err != nil {
				if errors.Is(err, unix.EINTR) {
					continue
				}
				return
			}
			if n > 0 && fds[0].Revents&(unix.POLLIN|unix.POLLHUP|unix.POLLERR) != 0 {
				if fnDNSServiceProcessResult(ref) != kDNSServiceErrNoError {
					return
				}
			}
		}
	}()
	return adv, nil
}

type mdnsBrowseItem struct {
	ifIdx   uint32
	name    string
	regtype string
	domain  string
}

type mdnsBrowseState struct {
	mu    sync.Mutex
	items map[string]mdnsBrowseItem
}

func (s *mdnsBrowseState) add(item mdnsBrowseItem, _ bool) {
	key := fmt.Sprintf("%d|%s|%s|%s", item.ifIdx, item.name, item.regtype, item.domain)
	s.mu.Lock()
	if s.items == nil {
		s.items = map[string]mdnsBrowseItem{}
	}
	s.items[key] = item
	s.mu.Unlock()
}

func (s *mdnsBrowseState) snapshot() []mdnsBrowseItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]mdnsBrowseItem, 0, len(s.items))
	for _, it := range s.items {
		out = append(out, it)
	}
	return out
}

type mdnsResolveResult struct {
	host string
	port int
	txt  map[string]string
	err  error
}

type mdnsResolveState struct {
	once sync.Once
	ch   chan mdnsResolveResult
}

func (s *mdnsResolveState) finish(res mdnsResolveResult) {
	s.once.Do(func() {
		s.ch <- res
	})
}

const maxMDNSResolveItems = 16

func browseMDNS(ctx context.Context) ([]MDNSService, error) {
	if err := initDNSSD(); err != nil {
		return nil, err
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
	}
	// SF-2A-3：将总超时拆分为收集窗口（75%，满足 RFC 6762 750ms 探测期）与解析窗口（25%），
	// 解析与 LookupIP 均继承父 ctx，严格受调用方取消与总截止时间约束，且按 host 缓存 IP 解析并限制最大解析条目数。
	browseBudget := 1500 * time.Millisecond
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 {
			browseBudget = (rem * 3) / 4
			if rem-browseBudget < 400*time.Millisecond && rem > 600*time.Millisecond {
				browseBudget = rem - 400*time.Millisecond
			}
			if browseBudget > 3500*time.Millisecond {
				browseBudget = 3500 * time.Millisecond
			}
		}
	}
	browseCtx, browseCancel := context.WithTimeout(ctx, browseBudget)
	defer browseCancel()

	st := &mdnsBrowseState{}
	handle := registerMDNSHandle(st)
	defer unregisterMDNSHandle(handle)

	typePtr, typeKeep := cStringPtr(MDNSServiceType)
	var ref uintptr
	rc := fnDNSServiceBrowse(&ref, 0, 0, typePtr, nil, mdnsBrowseCallback, handle)
	runtime.KeepAlive(typeKeep)
	if rc != kDNSServiceErrNoError || ref == 0 {
		return nil, fmt.Errorf("mdns: DNSServiceBrowse failed (%d)", rc)
	}
	func() {
		defer fnDNSServiceRefDeallocate(ref)
		fd := fnDNSServiceRefSockFD(ref)
		if fd < 0 {
			return
		}
		for {
			if browseCtx.Err() != nil {
				return
			}
			fds := []unix.PollFd{{Fd: fd, Events: unix.POLLIN}}
			n, err := unix.Poll(fds, 40)
			if err != nil {
				if errors.Is(err, unix.EINTR) {
					continue
				}
				return
			}
			if n > 0 && fds[0].Revents&(unix.POLLIN|unix.POLLHUP|unix.POLLERR) != 0 {
				if fnDNSServiceProcessResult(ref) != kDNSServiceErrNoError {
					return
				}
			}
		}
	}()
	if ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, ctx.Err()
	}

	items := st.snapshot()
	if len(items) == 0 {
		return nil, nil
	}
	if len(items) > maxMDNSResolveItems {
		items = items[:maxMDNSResolveItems]
	}

	seen := map[string]MDNSService{}
	ipCache := map[string][]string{}
	for _, it := range items {
		if ctx.Err() != nil {
			break
		}
		rctx, rcancel := context.WithTimeout(ctx, 500*time.Millisecond)
		res, err := resolveMDNSItem(rctx, it)
		rcancel()
		if err != nil || res.port <= 0 {
			continue
		}
		anonID := strings.ToLower(strings.TrimSpace(res.txt["id"]))
		if !validAnonymousMDNSID(anonID) {
			continue
		}
		hostClean := strings.TrimSuffix(strings.TrimSpace(res.host), ".")
		var addrs []string
		if hostClean != "" {
			if cached, ok := ipCache[hostClean]; ok {
				addrs = cached
			} else if ctx.Err() == nil {
				lctx, lcancel := context.WithTimeout(ctx, 300*time.Millisecond)
				ips, _ := net.DefaultResolver.LookupIP(lctx, "ip4", hostClean)
				lcancel()
				addrSet := map[string]struct{}{}
				for _, ip := range ips {
					if v4 := ip.To4(); v4 != nil && !v4.IsLoopback() && !v4.IsLinkLocalUnicast() && !v4.IsLinkLocalMulticast() {
						s := v4.String()
						if _, dup := addrSet[s]; !dup {
							addrSet[s] = struct{}{}
							addrs = append(addrs, s)
						}
					}
				}
				sort.Strings(addrs)
				ipCache[hostClean] = addrs
			}
		}
		prev, exists := seen[anonID]
		if !exists {
			seen[anonID] = MDNSService{
				AnonID:   anonID,
				Instance: it.name,
				Host:     hostClean,
				Addrs:    addrs,
				Port:     res.port,
			}
		} else if len(prev.Addrs) == 0 && len(addrs) > 0 {
			prev.Addrs = addrs
			seen[anonID] = prev
		}
	}

	out := make([]MDNSService, 0, len(seen))
	for _, svc := range seen {
		out = append(out, svc)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AnonID < out[j].AnonID })
	return out, nil
}

func resolveMDNSItem(ctx context.Context, it mdnsBrowseItem) (mdnsResolveResult, error) {
	st := &mdnsResolveState{ch: make(chan mdnsResolveResult, 1)}
	handle := registerMDNSHandle(st)
	defer unregisterMDNSHandle(handle)

	namePtr, nameKeep := cStringPtr(it.name)
	typePtr, typeKeep := cStringPtr(it.regtype)
	domPtr, domKeep := cStringPtr(it.domain)

	var ref uintptr
	rc := fnDNSServiceResolve(&ref, 0, it.ifIdx, namePtr, typePtr, domPtr, mdnsResolveCallback, handle)
	runtime.KeepAlive(nameKeep)
	runtime.KeepAlive(typeKeep)
	runtime.KeepAlive(domKeep)
	if rc != kDNSServiceErrNoError || ref == 0 {
		return mdnsResolveResult{}, fmt.Errorf("DNSServiceResolve failed (%d)", rc)
	}
	defer fnDNSServiceRefDeallocate(ref)

	fd := fnDNSServiceRefSockFD(ref)
	if fd < 0 {
		return mdnsResolveResult{}, errors.New("invalid DNSServiceResolve socket")
	}
	for {
		select {
		case res := <-st.ch:
			return res, res.err
		default:
		}
		if ctx.Err() != nil {
			return mdnsResolveResult{}, ctx.Err()
		}
		fds := []unix.PollFd{{Fd: fd, Events: unix.POLLIN}}
		n, err := unix.Poll(fds, 40)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return mdnsResolveResult{}, err
		}
		if n > 0 && fds[0].Revents&(unix.POLLIN|unix.POLLHUP|unix.POLLERR) != 0 {
			if rc := fnDNSServiceProcessResult(ref); rc != kDNSServiceErrNoError {
				return mdnsResolveResult{}, fmt.Errorf("DNSServiceProcessResult failed (%d)", rc)
			}
		}
	}
}
