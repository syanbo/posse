package main

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"posse/internal/deviceui"
	"posse/plugins/ios/internal/iosdevice"
	"posse/plugins/ios/internal/iossim"
)

type iosHoldPolicyKey struct{}

type iosHoldPolicy struct {
	mutating    bool
	heldDevices []string
}

func withIOSHoldPolicy(ctx context.Context, mutating bool, heldDevices []string) context.Context {
	if !mutating || len(heldDevices) == 0 {
		return ctx
	}
	return context.WithValue(ctx, iosHoldPolicyKey{}, iosHoldPolicy{
		mutating:    mutating,
		heldDevices: heldDevices,
	})
}

func isManualControlError(err error) bool {
	if err == nil {
		return false
	}
	var ae *deviceui.ActionError
	return errors.As(err, &ae) && ae.Code == deviceui.ErrCodeManualControl
}

// isCanonicalIOSDeviceID 校验设备标识是否为标准 iOS UDID（24/25/32/36/40 位十六进制或带连字符格式），
// 用于在人工接管校验中区分明确 UDID 与 "booted"、"all" 或设备名称别名。
func isCanonicalIOSDeviceID(s string) bool {
	s = strings.TrimSpace(s)
	if looksLikeUDID(s) {
		return true
	}
	// 允许无连字符 32 位十六进制模拟器 UUID（与 iosdevice.SameUDID 对齐）。
	if len(s) == 32 {
		for i := 0; i < len(s); i++ {
			c := s[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
		return true
	}
	return false
}

func checkIOSHold(ctx context.Context, udid string) error {
	p, ok := ctx.Value(iosHoldPolicyKey{}).(iosHoldPolicy)
	if !ok || !p.mutating || len(p.heldDevices) == 0 || strings.TrimSpace(udid) == "" {
		return nil
	}
	for _, h := range p.heldDevices {
		if iosdevice.SameUDID(h, udid) {
			ae := deviceui.NewActionError(deviceui.ErrCodeManualControl, deviceui.PhasePreflight, deviceui.EffectNone, "device is held for manual control; release control on the device canvas to resume")
			ae.Retryable = false
			ae.Reason = "manual_control"
			return ae
		}
	}
	return nil
}

func checkAnyIOSHold(ctx context.Context) error {
	p, ok := ctx.Value(iosHoldPolicyKey{}).(iosHoldPolicy)
	if !ok || !p.mutating || len(p.heldDevices) == 0 {
		return nil
	}
	ae := deviceui.NewActionError(deviceui.ErrCodeManualControl, deviceui.PhasePreflight, deviceui.EffectNone, "device is held for manual control; release control on the device canvas to resume")
	ae.Retryable = false
	ae.Reason = "manual_control"
	return ae
}

// checkSimTargetHold 针对 boot / shutdown 支持 booted / all / 模拟器名称 / UDID，逐台核查是否命中人工接管。
func checkSimTargetHold(ctx context.Context, tc iossim.Toolchain, target string, onlyBootedForKeyword bool) error {
	p, ok := ctx.Value(iosHoldPolicyKey{}).(iosHoldPolicy)
	if !ok || !p.mutating || len(p.heldDevices) == 0 {
		return nil
	}
	if err := checkIOSHold(ctx, target); err != nil {
		return err
	}
	devs, err := tc.ListDevices(ctx)
	if err != nil {
		if strings.EqualFold(target, "booted") || strings.EqualFold(target, "all") || !isCanonicalIOSDeviceID(target) {
			return checkAnyIOSHold(ctx)
		}
		return nil
	}
	matchedAny := false
	for _, d := range devs {
		match := false
		switch {
		case strings.EqualFold(target, "all"):
			match = true
		case strings.EqualFold(target, "booted"):
			match = !onlyBootedForKeyword || strings.EqualFold(d.State, "Booted")
		default:
			match = iosdevice.SameUDID(d.UDID, target) || strings.EqualFold(d.Name, target)
		}
		if match {
			matchedAny = true
			if herr := checkIOSHold(ctx, d.UDID); herr != nil {
				return herr
			}
		}
	}
	// 非规范 UDID 且未命中任何已知模拟器时，在存在人工接管期间保守拒绝，防止未知别名绕过。
	if !matchedAny && !isCanonicalIOSDeviceID(target) && !strings.EqualFold(target, "booted") && !strings.EqualFold(target, "all") {
		return checkAnyIOSHold(ctx)
	}
	return nil
}

type resolvedIOSDevice struct {
	UDID     string
	Name     string
	Physical bool
	PhysDev  iosdevice.Device
	SimDev   iossim.Device
}

func (s *iosPluginServer) findPhysicalDevice(ctx context.Context, want string) (iosdevice.Device, bool) {
	if strings.TrimSpace(want) == "" {
		return iosdevice.Device{}, false
	}
	devs, err := s.listUSBDevices(ctx)
	if err != nil {
		return iosdevice.Device{}, false
	}
	for _, d := range devs {
		if iosdevice.SameUDID(d.UDID, want) || strings.EqualFold(d.Name, want) || strings.EqualFold(d.DisplayName(), want) {
			return d, true
		}
	}
	return iosdevice.Device{}, false
}

// resolveAnyIOSDevice 统一解析物理 USB 真机或本地模拟器：
// - 显式指定 want 时，优先精确匹配物理真机，再匹配模拟器；
// - 未指定 want 时，优先沿用已启动的模拟器（保持历史脚本兼容），若无已启动模拟器则自动命中唯一在线的 USB 真机。
func (s *iosPluginServer) resolveAnyIOSDevice(ctx context.Context, want string) (resolvedIOSDevice, error) {
	physList, _ := s.listUSBDevices(ctx)
	tc, tcErr := s.discoverSimToolchain()
	var sims []iossim.Device
	if tcErr == nil {
		sims, _ = tc.ListDevices(ctx)
	}

	if strings.TrimSpace(want) != "" {
		for _, d := range physList {
			if iosdevice.SameUDID(d.UDID, want) || strings.EqualFold(d.Name, want) || strings.EqualFold(d.DisplayName(), want) {
				if herr := checkIOSHold(ctx, d.UDID); herr != nil {
					return resolvedIOSDevice{}, herr
				}
				return resolvedIOSDevice{UDID: d.UDID, Name: d.DisplayName(), Physical: true, PhysDev: d}, nil
			}
		}
		for _, d := range sims {
			if iosdevice.SameUDID(d.UDID, want) || strings.EqualFold(d.Name, want) {
				if herr := checkIOSHold(ctx, d.UDID); herr != nil {
					return resolvedIOSDevice{}, herr
				}
				return resolvedIOSDevice{UDID: d.UDID, Name: d.DisplayName(), Physical: false, SimDev: d}, nil
			}
		}
		return resolvedIOSDevice{}, fmt.Errorf("iOS device %q not found", want)
	}

	for _, d := range sims {
		if d.Booted() {
			if herr := checkIOSHold(ctx, d.UDID); herr != nil {
				return resolvedIOSDevice{}, herr
			}
			return resolvedIOSDevice{UDID: d.UDID, Name: d.DisplayName(), Physical: false, SimDev: d}, nil
		}
	}
	for _, d := range physList {
		if s.isUSBDisconnected(d.UDID) {
			continue
		}
		if herr := checkIOSHold(ctx, d.UDID); herr != nil {
			return resolvedIOSDevice{}, herr
		}
		return resolvedIOSDevice{UDID: d.UDID, Name: d.DisplayName(), Physical: true, PhysDev: d}, nil
	}
	return resolvedIOSDevice{}, errors.New("no booted iOS simulator or USB iPhone found")
}

// resolvePhysicalIOSDevice 专用于物理真机专属命令（如仅限真机的操作），避免本地存在已启动模拟器时未传 -u 误路由到模拟器。
func (s *iosPluginServer) resolvePhysicalIOSDevice(ctx context.Context, want string) (iosdevice.Device, error) {
	physList, err := s.listUSBDevices(ctx)
	if err != nil {
		return iosdevice.Device{}, err
	}
	want = strings.TrimSpace(want)
	if want != "" {
		for _, d := range physList {
			if iosdevice.SameUDID(d.UDID, want) || strings.EqualFold(d.Name, want) || strings.EqualFold(d.DisplayName(), want) {
				if herr := checkIOSHold(ctx, d.UDID); herr != nil {
					return iosdevice.Device{}, herr
				}
				return d, nil
			}
		}
		return iosdevice.Device{}, fmt.Errorf("USB physical iOS device %q not found", want)
	}
	for _, d := range physList {
		if s.isUSBDisconnected(d.UDID) {
			continue
		}
		if herr := checkIOSHold(ctx, d.UDID); herr != nil {
			return iosdevice.Device{}, herr
		}
		return d, nil
	}
	return iosdevice.Device{}, errors.New("no USB physical iOS device found")
}

// parsePhysicalVirtualPath 将真机只读文件浏览器的虚拟路径解析为 devicectl 域参数：
//   - "/" -> root
//   - "/crashes[/sub...]" -> domainType="systemCrashLogs", rel="sub..."
//   - "/containers" -> containers 列表根
//   - "/containers/<bundleId>[/sub...]" -> domainType="appDataContainer", domainID="<bundleId>", rel="sub..."
func parsePhysicalVirtualPath(raw string) (kind, domainType, domainID, rel string, err error) {
	clean := path.Clean("/" + strings.TrimSpace(raw))
	if clean == "/" {
		return "root", "", "", "", nil
	}
	parts := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	switch parts[0] {
	case "crashes":
		return "domain", "systemCrashLogs", "", strings.Join(parts[1:], "/"), nil
	case "containers":
		if len(parts) == 1 {
			return "containers_root", "", "", "", nil
		}
		return "domain", "appDataContainer", parts[1], strings.Join(parts[2:], "/"), nil
	default:
		return "", "", "", "", fmt.Errorf("unsupported virtual path %q", raw)
	}
}
