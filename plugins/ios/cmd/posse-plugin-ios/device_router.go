package main

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"posse/plugins/ios/internal/iosdevice"
	"posse/plugins/ios/internal/iossim"
)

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
	devs, err := iosdevice.NewClient("").ListUSBDevices(ctx)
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
	physList, _ := iosdevice.NewClient("").ListUSBDevices(ctx)
	tc, tcErr := iossim.DiscoverToolchain("")
	var sims []iossim.Device
	if tcErr == nil {
		sims, _ = tc.ListDevices(ctx)
	}

	if strings.TrimSpace(want) != "" {
		for _, d := range physList {
			if iosdevice.SameUDID(d.UDID, want) || strings.EqualFold(d.Name, want) || strings.EqualFold(d.DisplayName(), want) {
				return resolvedIOSDevice{UDID: d.UDID, Name: d.DisplayName(), Physical: true, PhysDev: d}, nil
			}
		}
		for _, d := range sims {
			if iosdevice.SameUDID(d.UDID, want) || strings.EqualFold(d.Name, want) {
				return resolvedIOSDevice{UDID: d.UDID, Name: d.DisplayName(), Physical: false, SimDev: d}, nil
			}
		}
		return resolvedIOSDevice{}, fmt.Errorf("iOS device %q not found", want)
	}

	for _, d := range sims {
		if d.Booted() {
			return resolvedIOSDevice{UDID: d.UDID, Name: d.DisplayName(), Physical: false, SimDev: d}, nil
		}
	}
	if len(physList) > 0 {
		d := physList[0]
		return resolvedIOSDevice{UDID: d.UDID, Name: d.DisplayName(), Physical: true, PhysDev: d}, nil
	}
	return resolvedIOSDevice{}, errors.New("no booted iOS simulator or USB iPhone found")
}

// resolvePhysicalIOSDevice 专用于物理真机专属命令（如 crashes / pull），避免本地存在已启动模拟器时未传 -u 误路由到模拟器。
func (s *iosPluginServer) resolvePhysicalIOSDevice(ctx context.Context, want string) (iosdevice.Device, error) {
	physList, err := iosdevice.NewClient("").ListUSBDevices(ctx)
	if err != nil {
		return iosdevice.Device{}, err
	}
	want = strings.TrimSpace(want)
	if want != "" {
		for _, d := range physList {
			if iosdevice.SameUDID(d.UDID, want) || strings.EqualFold(d.Name, want) || strings.EqualFold(d.DisplayName(), want) {
				return d, nil
			}
		}
		return iosdevice.Device{}, fmt.Errorf("USB physical iOS device %q not found", want)
	}
	if len(physList) == 0 {
		return iosdevice.Device{}, errors.New("no USB physical iOS device found")
	}
	return physList[0], nil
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
