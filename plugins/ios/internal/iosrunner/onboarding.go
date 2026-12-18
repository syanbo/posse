package iosrunner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"howett.net/plist"

	"posse/plugins/ios/internal/iosdevice"
	"posse/plugins/ios/internal/iossim"
)

// SigningTeam 合并展示钥匙串已有证书与 Xcode 已登录账号（IDEProvisioningTeams），
// 即使全新用户从未生成过本地证书，也可直接选取自己的免费 Personal Team 并由 Xcode 自动签发。
type SigningTeam struct {
	TeamID   string `json:"teamId"`
	Name     string `json:"name"`
	TeamType string `json:"teamType,omitempty"` // "Company" | "Individual" | "Personal Team" | "Keychain"
	Free     bool   `json:"free,omitempty"`
	CertSHA1 string `json:"certSha1,omitempty"`
	CertName string `json:"certName,omitempty"`
	NotAfter string `json:"notAfter,omitempty"`
	HasCert  bool   `json:"hasCert"`
}

// DoctorCheck 描述真机 L2 点控的一条前置环境体检项。
type DoctorCheck struct {
	ID     string `json:"id"`     // "xcode" | "signing" | "usb" | "developer_mode" | "ddi" | "runner_build"
	Status string `json:"status"` // "ok" | "warn" | "fail"
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
	Fix    string `json:"fix,omitempty"`
}

// DoctorReport 汇总当前本机与目标 USB iPhone 的 L2 就绪体检结果。
type DoctorReport struct {
	Ready      bool                     `json:"ready"`
	XcodePath  string                   `json:"xcodePath,omitempty"`
	Toolchain  *iossim.ToolchainSummary `json:"toolchain,omitempty"`
	DeviceUDID string                   `json:"deviceUdid,omitempty"`
	DeviceName string                   `json:"deviceName,omitempty"`
	Teams      []SigningTeam            `json:"teams,omitempty"`
	Checks     []DoctorCheck            `json:"checks"`
}

// ListSigningTeams 合并枚举钥匙串开发证书与 Xcode 偏好设置中已登录的 Apple Team。
func ListSigningTeams(ctx context.Context) ([]SigningTeam, error) {
	ids, idErr := ListSigningIdentities(ctx)
	xcodeTeams := readXcodeProvisioningTeams()
	merged := mergeSigningTeams(ids, xcodeTeams)
	if len(merged) == 0 && idErr != nil {
		return nil, idErr
	}
	return merged, nil
}

type xcodeTeamEntry struct {
	TeamID   string `plist:"teamID"`
	TeamName string `plist:"teamName"`
	TeamType string `plist:"teamType"`
	Free     bool   `plist:"isFreeProvisioningTeam"`
}

func readXcodeProvisioningTeams() []xcodeTeamEntry {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(home, "Library", "Preferences", "com.apple.dt.Xcode.plist"))
	if err != nil || len(raw) == 0 {
		return nil
	}
	return parseXcodeProvisioningTeams(raw)
}

func parseXcodeProvisioningTeams(raw []byte) []xcodeTeamEntry {
	var doc struct {
		IDEProvisioningTeams map[string][]xcodeTeamEntry `plist:"IDEProvisioningTeams"`
	}
	if _, err := plist.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	var out []xcodeTeamEntry
	seen := map[string]bool{}
	for _, list := range doc.IDEProvisioningTeams {
		for _, t := range list {
			id := strings.ToUpper(strings.TrimSpace(t.TeamID))
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			t.TeamID = id
			t.TeamName = strings.TrimSpace(t.TeamName)
			t.TeamType = strings.TrimSpace(t.TeamType)
			out = append(out, t)
		}
	}
	return out
}

func mergeSigningTeams(ids []SigningIdentity, xcodeTeams []xcodeTeamEntry) []SigningTeam {
	byID := map[string]*SigningTeam{}
	for _, xt := range xcodeTeams {
		id := strings.ToUpper(strings.TrimSpace(xt.TeamID))
		if id == "" {
			continue
		}
		name := xt.TeamName
		if name == "" {
			name = id
		}
		byID[id] = &SigningTeam{
			TeamID:   id,
			Name:     name,
			TeamType: xt.TeamType,
			Free:     xt.Free,
		}
	}
	for _, cert := range ids {
		id := strings.ToUpper(strings.TrimSpace(cert.TeamID))
		if id == "" {
			continue
		}
		cur, ok := byID[id]
		if !ok {
			cur = &SigningTeam{
				TeamID:   id,
				Name:     cert.CommonName,
				TeamType: "Keychain",
			}
			byID[id] = cur
		}
		if !cur.HasCert {
			cur.HasCert = true
			cur.CertSHA1 = cert.SHA1
			cur.CertName = cert.CommonName
			cur.NotAfter = cert.NotAfter
		}
	}
	out := make([]SigningTeam, 0, len(byID))
	for _, t := range byID {
		out = append(out, *t)
	}
	// 排序优先级：1) 付费且已有证书 -> 2) 付费无证书 -> 3) 免费且已有证书 -> 4) 免费无证书。
	rank := func(t SigningTeam) int {
		score := 0
		if !t.Free {
			score += 2
		}
		if t.HasCert {
			score += 1
		}
		return score
	}
	slices.SortStableFunc(out, func(a, b SigningTeam) int {
		if ra, rb := rank(a), rank(b); ra != rb {
			if ra > rb {
				return -1
			}
			return 1
		}
		return strings.Compare(a.TeamID, b.TeamID)
	})
	return out
}

func detectXcodeDeveloperDir(ctx context.Context) (string, bool) {
	out, err := exec.CommandContext(ctx, "xcode-select", "-p").Output()
	if err != nil {
		return "", false
	}
	dir := strings.TrimSpace(string(out))
	if dir == "" {
		return "", false
	}
	dir = filepath.Clean(dir)
	// CommandLineTools 不包含 iOS SDK 与真机签名工具，必须指向完整 Xcode.app。
	if strings.Contains(strings.ToLower(dir), "commandlinetools") {
		return dir, false
	}
	if _, err := os.Stat(filepath.Join(dir, "usr", "bin", "xcodebuild")); err != nil {
		return dir, false
	}
	return dir, true
}

// RunDoctor 执行真机 L2 点控的 6 项前置环境体检，为首次使用的外部用户给出精确排障引导。
func RunDoctor(ctx context.Context, dataDir, udid string) DoctorReport {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = DefaultDataDir()
	}
	rep := DoctorReport{Ready: true}

	// 1. 完整 Xcode 环境与多 Xcode / Simulator Runtime 诊断信息
	xcodeDir, xcodeOK := detectXcodeDeveloperDir(ctx)
	rep.XcodePath = xcodeDir
	var tcSummary *iossim.ToolchainSummary
	if tc, err := iossim.DiscoverToolchain(""); err == nil {
		s := tc.InspectSummary(ctx)
		tcSummary = &s
		rep.Toolchain = tcSummary
	}
	if xcodeOK {
		detail := fmt.Sprintf("%s (%s)", detectXcodeVersion(ctx), xcodeDir)
		status := "ok"
		fix := ""
		if tcSummary != nil && len(tcSummary.InstalledXcodes) > 1 {
			var others []string
			for _, x := range tcSummary.InstalledXcodes {
				if x.DeveloperDir != xcodeDir {
					label := strings.TrimSpace(x.Version)
					if label != "" {
						others = append(others, fmt.Sprintf("Xcode %s", label))
					} else {
						others = append(others, filepath.Base(x.AppPath))
					}
				}
			}
			if len(others) > 0 {
				detail += fmt.Sprintf(" | also installed: %s", strings.Join(others, ", "))
			}
			if tcSummary.DeveloperDir != "" && tcSummary.DeveloperDir != xcodeDir {
				status = "warn"
				fix = fmt.Sprintf("Posse simulator toolchain uses %s while xcode-select uses %s; set DEVELOPER_DIR or POSSE_XCODE_DIR if builds target a specific Xcode", tcSummary.DeveloperDir, xcodeDir)
			}
		}
		rep.Checks = append(rep.Checks, DoctorCheck{
			ID:     "xcode",
			Status: status,
			Label:  "Xcode",
			Detail: detail,
			Fix:    fix,
		})
	} else {
		rep.Ready = false
		rep.Checks = append(rep.Checks, DoctorCheck{
			ID:     "xcode",
			Status: "fail",
			Label:  "Xcode",
			Detail: "Full Xcode is required (Command Line Tools is not enough)",
			Fix:    "Install Xcode from App Store and run: sudo xcode-select -s /Applications/Xcode.app/Contents/Developer",
		})
	}
	if tcSummary != nil && len(tcSummary.Runtimes) > 0 {
		var rtNames []string
		for _, r := range tcSummary.Runtimes {
			if !r.Available {
				continue
			}
			if r.BuildVersion != "" {
				rtNames = append(rtNames, fmt.Sprintf("%s (%s)", r.Name, r.BuildVersion))
			} else {
				rtNames = append(rtNames, r.Name)
			}
		}
		if len(rtNames) > 0 {
			rep.Checks = append(rep.Checks, DoctorCheck{
				ID:     "sim_runtimes",
				Status: "ok",
				Label:  "Simulator Runtimes",
				Detail: strings.Join(rtNames, ", "),
			})
		}
	}

	// 2. Apple 签名 Team（钥匙串证书 + Xcode 已登录账号）
	teams, _ := ListSigningTeams(ctx)
	rep.Teams = teams
	if len(teams) > 0 {
		detail := fmt.Sprintf("%d team(s) available", len(teams))
		rep.Checks = append(rep.Checks, DoctorCheck{
			ID:     "signing",
			Status: "ok",
			Label:  "Apple Signing Team",
			Detail: detail,
		})
	} else {
		rep.Ready = false
		rep.Checks = append(rep.Checks, DoctorCheck{
			ID:     "signing",
			Status: "fail",
			Label:  "Apple Signing Team",
			Detail: "No Apple ID signing team found in Xcode or Keychain",
			Fix:    "Open Xcode -> Settings -> Accounts and sign in with your Apple ID (free Personal Team works)",
		})
	}

	// 3. USB 真机连接与配对
	devs, devErr := iosdevice.NewClient("").ListUSBDevices(ctx)
	var target *iosdevice.Device
	if devErr == nil {
		for i := range devs {
			if udid == "" || iosdevice.SameUDID(devs[i].UDID, udid) {
				target = &devs[i]
				break
			}
		}
	}
	if target == nil {
		rep.Ready = false
		rep.Checks = append(rep.Checks, DoctorCheck{
			ID:     "usb",
			Status: "fail",
			Label:  "USB iPhone",
			Detail: "No wired USB iPhone detected",
			Fix:    "Connect iPhone via USB cable, unlock it, and tap Trust This Computer",
		})
	} else {
		rep.DeviceUDID = target.UDID
		rep.DeviceName = target.DisplayName()
		if !strings.EqualFold(target.PairingState, "paired") {
			rep.Ready = false
			rep.Checks = append(rep.Checks, DoctorCheck{
				ID:     "usb",
				Status: "fail",
				Label:  "USB iPhone",
				Detail: target.DisplayName(),
				Fix:    "Unlock iPhone and tap Trust This Computer",
			})
		} else {
			rep.Checks = append(rep.Checks, DoctorCheck{
				ID:     "usb",
				Status: "ok",
				Label:  "USB iPhone",
				Detail: target.DisplayName(),
			})
		}

		// 4. 开发者模式
		if strings.EqualFold(target.DeveloperModeStatus, "enabled") {
			rep.Checks = append(rep.Checks, DoctorCheck{
				ID:     "developer_mode",
				Status: "ok",
				Label:  "Developer Mode",
				Detail: "Enabled",
			})
		} else {
			rep.Ready = false
			rep.Checks = append(rep.Checks, DoctorCheck{
				ID:     "developer_mode",
				Status: "fail",
				Label:  "Developer Mode",
				Detail: "Disabled on iPhone",
				Fix:    "On iPhone open Settings -> Privacy & Security -> Developer Mode, turn it on and reboot",
			})
		}

		// 5. Developer Disk Image (DDI)
		if target.DDIAvailable {
			rep.Checks = append(rep.Checks, DoctorCheck{
				ID:     "ddi",
				Status: "ok",
				Label:  "Developer Disk Image",
				Detail: "Ready",
			})
		} else {
			rep.Checks = append(rep.Checks, DoctorCheck{
				ID:     "ddi",
				Status: "warn",
				Label:  "Developer Disk Image",
				Detail: "Not mounted yet (Xcode will mount on first launch)",
			})
		}
	}

	// 6. 本地 Runner 编译缓存状态
	cfg, _ := LoadConfig(dataDir)
	if cfg.TeamID != "" {
		bundleID := cfg.BundleID
		if bundleID == "" {
			bundleID = DefaultBundleID(cfg.TeamID)
		}
		targetUDID := rep.DeviceUDID
		if targetUDID == "" {
			targetUDID = udid
		}
		key := ComputeCacheKey(ProjectSourceHash(), cfg.TeamID, bundleID, targetUDID, detectXcodeVersion(ctx))
		metaPath := filepath.Join(dataDir, "builds", key, "build.json")
		if cached, ok := loadValidCachedBuild(metaPath, targetUDID); ok {
			status := "ok"
			detail := fmt.Sprintf("Cached (%s)", bundleID)
			if prof, exists, perr := parseEmbeddedProvisioningProfile(filepath.Join(cached.RunnerAppPath, "embedded.mobileprovision")); exists && perr == nil && !prof.ExpirationDate.IsZero() {
				daysLeft := ProfileDaysLeft(prof.ExpirationDate, time.Now())
				if daysLeft <= 2 {
					status = "warn"
					detail = fmt.Sprintf("Cached (%s, profile expires in %d day(s))", bundleID, max(1, daysLeft))
				} else if daysLeft <= 14 {
					detail = fmt.Sprintf("Cached (%s, %d day(s) left)", bundleID, daysLeft)
				}
			}
			rep.Checks = append(rep.Checks, DoctorCheck{
				ID:     "runner_build",
				Status: status,
				Label:  "Posse Runner Build",
				Detail: detail,
			})
		} else {
			rep.Checks = append(rep.Checks, DoctorCheck{
				ID:     "runner_build",
				Status: "warn",
				Label:  "Posse Runner Build",
				Detail: "Not built yet (click Build & Enable to sign for this iPhone)",
			})
		}
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{
			ID:     "runner_build",
			Status: "warn",
			Label:  "Posse Runner Build",
			Detail: "Select a signing team below and click Build & Enable",
		})
	}

	return rep
}
