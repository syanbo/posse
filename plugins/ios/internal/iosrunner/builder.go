package iosrunner

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"howett.net/plist"

	"posse/plugins/ios/internal/iosdevice"
)

// buildMu 串行化 Runner 构建目录写入，防止并发点击重新编译或 CLI/GUI 竞态破坏 src/dd。
var buildMu sync.Mutex

// SigningIdentity 描述本机钥匙串中可用于 iOS 真机签名的开发证书。
type SigningIdentity struct {
	SHA1       string `json:"sha1"`
	CommonName string `json:"commonName"`
	TeamID     string `json:"teamId"`
	NotAfter   string `json:"notAfter,omitempty"`
}

// BuildSpec 指定编译与签名 PosseIOSRunner 所需参数。
type BuildSpec struct {
	DataDir      string
	UDID         string
	TeamID       string
	BundleID     string
	CertSHA1     string
	ForceRebuild bool
	OnProgress   func(string)
}

// BuildResult 表示编译/签名完成并落盘缓存的 Runner 产物。
type BuildResult struct {
	CacheKey      string `json:"cacheKey"`
	XCTestRunPath string `json:"xctestrunPath"`
	RunnerAppPath string `json:"runnerAppPath"`
	TeamID        string `json:"teamId"`
	BundleID      string `json:"bundleId"`
	CertSHA1      string `json:"certSha1,omitempty"`
	XcodeVersion  string `json:"xcodeVersion,omitempty"`
	BuiltAt       string `json:"builtAt,omitempty"`
	Cached        bool   `json:"cached"`
}

// RunnerError 提供面向 GUI 与 CLI 的分类错误码与可读修复引导。
type RunnerError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Detail  string `json:"detail,omitempty"`
}

func (e *RunnerError) Error() string {
	return e.Message
}

var identityLineRe = regexp.MustCompile(`^\s*\d+\)\s+([0-9A-Fa-f]{40})\s+"([^"]+)"`)

// ListSigningIdentities 枚举本机钥匙串中有效的 Apple Development / iPhone Developer 证书及其真实 Team ID（证书 OU 字段）。
func ListSigningIdentities(ctx context.Context) ([]SigningIdentity, error) {
	out, err := exec.CommandContext(ctx, "security", "find-identity", "-v", "-p", "codesigning").Output()
	if err != nil {
		return nil, fmt.Errorf("list keychain signing identities: %w", err)
	}
	type rawID struct {
		sha1 string
		name string
	}
	var found []rawID
	seen := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		m := identityLineRe.FindStringSubmatch(line)
		if len(m) != 3 {
			continue
		}
		hash := strings.ToUpper(m[1])
		name := m[2]
		low := strings.ToLower(name)
		if !strings.Contains(low, "apple development") && !strings.Contains(low, "iphone developer") {
			continue
		}
		if seen[hash] {
			continue
		}
		seen[hash] = true
		found = append(found, rawID{sha1: hash, name: name})
	}
	if len(found) == 0 {
		return nil, nil
	}

	// 从钥匙串导出 PEM 证书并按 SHA-1 精确关联，提取 x509 Subject.OrganizationalUnit 作为 Apple Team ID。
	pemOut, _ := exec.CommandContext(ctx, "security", "find-certificate", "-a", "-p").Output()
	certMeta := parseCertTeamMap(pemOut)

	now := time.Now()
	ids := make([]SigningIdentity, 0, len(found))
	for _, r := range found {
		meta := certMeta[r.sha1]
		if !meta.notAfter.IsZero() && meta.notAfter.Before(now) {
			continue
		}
		teamID := meta.teamID
		if teamID == "" {
			teamID = extractParenToken(r.name)
		}
		id := SigningIdentity{
			SHA1:       r.sha1,
			CommonName: r.name,
			TeamID:     teamID,
		}
		if !meta.notAfter.IsZero() {
			id.NotAfter = meta.notAfter.Format("2006-01-02")
		}
		ids = append(ids, id)
	}
	slices.SortStableFunc(ids, func(a, b SigningIdentity) int {
		if a.TeamID != b.TeamID {
			return strings.Compare(a.TeamID, b.TeamID)
		}
		return strings.Compare(a.CommonName, b.CommonName)
	})
	return ids, nil
}

type certMetaInfo struct {
	teamID   string
	notAfter time.Time
}

func parseCertTeamMap(pemData []byte) map[string]certMetaInfo {
	out := map[string]certMetaInfo{}
	rest := pemData
	for len(rest) > 0 {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			break
		}
		if blk.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			continue
		}
		sum := sha1.Sum(cert.Raw)
		fp := strings.ToUpper(hex.EncodeToString(sum[:]))
		var ou string
		if len(cert.Subject.OrganizationalUnit) > 0 {
			ou = strings.TrimSpace(cert.Subject.OrganizationalUnit[0])
		}
		out[fp] = certMetaInfo{teamID: ou, notAfter: cert.NotAfter}
	}
	return out
}

func extractParenToken(s string) string {
	l := strings.LastIndexByte(s, '(')
	r := strings.LastIndexByte(s, ')')
	if l >= 0 && r > l+1 {
		return strings.TrimSpace(s[l+1 : r])
	}
	return ""
}

func detectXcodeVersion(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "xcodebuild", "-version").Output()
	if err != nil {
		return "unknown"
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) >= 2 {
		return strings.TrimSpace(lines[0]) + " " + strings.TrimSpace(lines[1])
	}
	if len(lines) == 1 {
		return strings.TrimSpace(lines[0])
	}
	return "unknown"
}

// ComputeCacheKey 根据工程源码指纹、Team ID、Bundle ID、目标真机 UDID 与 Xcode 版本生成缓存键。
func ComputeCacheKey(sourceHash, teamID, bundleID, udid, xcodeVer string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%s|%s|%s|%s",
		sourceHash,
		strings.ToUpper(strings.TrimSpace(teamID)),
		strings.ToLower(strings.TrimSpace(bundleID)),
		iosdevice.NormalizeUDID(udid),
		strings.TrimSpace(xcodeVer),
	)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Build 编译并签名内嵌 PosseIOSRunner，注入 Posse Runner 图标与名称，并将产物缓存于 0700 目录。
func Build(ctx context.Context, spec BuildSpec) (BuildResult, error) {
	teamID := strings.TrimSpace(spec.TeamID)
	if err := ValidateTeamID(teamID); err != nil {
		return BuildResult{}, &RunnerError{
			Code:    "signing_required",
			Message: "configure an Apple signing team in Runner Setup first",
			Detail:  err.Error(),
		}
	}
	bundleID := strings.TrimSpace(spec.BundleID)
	if bundleID == "" {
		bundleID = DefaultBundleID(teamID)
	}
	if err := ValidateBundleID(bundleID); err != nil {
		return BuildResult{}, err
	}
	dataDir := strings.TrimSpace(spec.DataDir)
	if dataDir == "" {
		dataDir = DefaultDataDir()
	}

	buildMu.Lock()
	defer buildMu.Unlock()

	xcodeVer := detectXcodeVersion(ctx)
	cacheKey := ComputeCacheKey(ProjectSourceHash(), teamID, bundleID, spec.UDID, xcodeVer)
	cacheDir := filepath.Join(dataDir, "builds", cacheKey)
	metaPath := filepath.Join(cacheDir, "build.json")

	if !spec.ForceRebuild {
		if cached, ok := loadValidCachedBuild(metaPath, spec.UDID); ok {
			cached.Cached = true
			return cached, nil
		}
	}

	if spec.OnProgress != nil {
		spec.OnProgress("1/3 Compiling & signing Posse Runner…")
	}

	srcDir := filepath.Join(cacheDir, "src")
	ddDir := filepath.Join(cacheDir, "dd")
	if err := os.RemoveAll(srcDir); err != nil {
		return BuildResult{}, err
	}
	if err := materializeProject(srcDir); err != nil {
		return BuildResult{}, fmt.Errorf("materialize runner project: %w", err)
	}

	dest := "generic/platform=iOS"
	if udid := strings.TrimSpace(spec.UDID); udid != "" && !strings.HasPrefix(udid, "-") {
		dest = "id=" + udid
	}
	args := []string{
		"build-for-testing",
		"-project", filepath.Join(srcDir, "PosseIOSRunner.xcodeproj"),
		"-scheme", "PosseIOSRunner",
		"-configuration", "Release",
		"-destination", dest,
		"-derivedDataPath", ddDir,
		"DEVELOPMENT_TEAM=" + teamID,
		"PRODUCT_BUNDLE_IDENTIFIER=" + bundleID,
		"CODE_SIGN_STYLE=Automatic",
		"-allowProvisioningUpdates",
	}
	cmd := exec.CommandContext(ctx, "xcodebuild", args...)
	var outBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf
	if err := cmd.Run(); err != nil {
		return BuildResult{}, ClassifyRunnerError(outBuf.String(), err)
	}

	xctestrun, runnerApp, err := locateBuildProducts(ddDir)
	if err != nil {
		return BuildResult{}, err
	}

	// 优先提取 xcodebuild 实际签名外层 -Runner.app 所用的叶子证书指纹，避免同 Team 多证书或手改 TeamID 时错配。
	certSHA1 := extractBundleLeafCertSHA1(ctx, runnerApp)
	if certSHA1 == "" {
		certSHA1 = strings.TrimSpace(spec.CertSHA1)
	}
	if certSHA1 == "" {
		certSHA1 = resolveTeamCertSHA1(ctx, teamID)
	}
	if certSHA1 != "" {
		if spec.OnProgress != nil {
			spec.OnProgress("2/3 Finalizing Posse Runner signature…")
		}
		// Xcode 在构建末尾会重写 -Runner.app/Info.plist，此处在构建完成后再注入图标/显示名并保留原 entitlements 重签外层 bundle。
		if err := injectIconAndResign(ctx, srcDir, runnerApp, certSHA1); err != nil {
			return BuildResult{}, fmt.Errorf("inject runner icon and resign: %w", err)
		}
	}

	res := BuildResult{
		CacheKey:      cacheKey,
		XCTestRunPath: xctestrun,
		RunnerAppPath: runnerApp,
		TeamID:        teamID,
		BundleID:      bundleID,
		CertSHA1:      certSHA1,
		XcodeVersion:  xcodeVer,
		BuiltAt:       time.Now().Format(time.RFC3339),
		Cached:        false,
	}
	if b, err := json.MarshalIndent(res, "", "  "); err == nil {
		_ = os.WriteFile(metaPath, b, 0o600)
	}
	return res, nil
}

func loadValidCachedBuild(metaPath, targetUDID string) (BuildResult, bool) {
	b, err := os.ReadFile(metaPath)
	if err != nil {
		return BuildResult{}, false
	}
	var res BuildResult
	if json.Unmarshal(b, &res) != nil {
		return BuildResult{}, false
	}
	if res.XCTestRunPath == "" || res.RunnerAppPath == "" {
		return BuildResult{}, false
	}
	if _, err := os.Stat(res.XCTestRunPath); err != nil {
		return BuildResult{}, false
	}
	if fi, err := os.Stat(res.RunnerAppPath); err != nil || !fi.IsDir() {
		return BuildResult{}, false
	}
	// 校验 embedded.mobileprovision 的有效期（防范免费账号 7 天过期）及目标设备 UDID 包含关系。
	if !validateEmbeddedProvisioningProfile(filepath.Join(res.RunnerAppPath, "embedded.mobileprovision"), targetUDID, time.Now()) {
		return BuildResult{}, false
	}
	return res, true
}

type embeddedProfileMeta struct {
	ExpirationDate     time.Time `plist:"ExpirationDate"`
	ProvisionedDevices []string  `plist:"ProvisionedDevices"`
}

func parseEmbeddedProvisioningProfile(profilePath string) (embeddedProfileMeta, bool, error) {
	raw, err := os.ReadFile(profilePath)
	if err != nil {
		if os.IsNotExist(err) {
			return embeddedProfileMeta{}, false, nil
		}
		return embeddedProfileMeta{}, false, err
	}
	start := bytes.Index(raw, []byte("<plist"))
	end := bytes.Index(raw, []byte("</plist>"))
	if start < 0 || end < start {
		return embeddedProfileMeta{}, true, errors.New("malformed embedded.mobileprovision")
	}
	xmlData := raw[start : end+len("</plist>")]
	var prof embeddedProfileMeta
	if _, err := plist.Unmarshal(xmlData, &prof); err != nil {
		return embeddedProfileMeta{}, true, err
	}
	return prof, true, nil
}

func validateEmbeddedProvisioningProfile(profilePath, targetUDID string, now time.Time) bool {
	prof, exists, err := parseEmbeddedProvisioningProfile(profilePath)
	if !exists {
		// 若无 mobileprovision 文件（例如测试桩或非真机产物），沿用文件存在性检查。
		return err == nil
	}
	if err != nil {
		return false
	}
	if !prof.ExpirationDate.IsZero() && prof.ExpirationDate.Before(now.Add(5*time.Minute)) {
		return false
	}
	if strings.TrimSpace(targetUDID) != "" && len(prof.ProvisionedDevices) > 0 {
		matched := false
		for _, dev := range prof.ProvisionedDevices {
			if iosdevice.SameUDID(dev, targetUDID) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// ProfileDaysLeft 计算描述文件剩余天数（向上取整，过期返回 0）。
func ProfileDaysLeft(exp, now time.Time) int {
	if exp.IsZero() || !exp.After(now) {
		return 0
	}
	rem := exp.Sub(now)
	days := int(rem / (24 * time.Hour))
	if rem%(24*time.Hour) > 0 {
		days++
	}
	return max(1, days)
}

// CachedBuildProfileExpiry 查询当前已缓存 Runner 产物的描述文件到期时间与剩余天数。
func CachedBuildProfileExpiry(ctx context.Context, dataDir, udid string) (time.Time, int, bool) {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = DefaultDataDir()
	}
	cfg, err := LoadConfig(dataDir)
	if err != nil || strings.TrimSpace(cfg.TeamID) == "" {
		return time.Time{}, 0, false
	}
	bundleID := strings.TrimSpace(cfg.BundleID)
	if bundleID == "" {
		bundleID = DefaultBundleID(cfg.TeamID)
	}
	key := ComputeCacheKey(ProjectSourceHash(), cfg.TeamID, bundleID, udid, detectXcodeVersion(ctx))
	metaPath := filepath.Join(dataDir, "builds", key, "build.json")
	res, ok := loadValidCachedBuild(metaPath, udid)
	if !ok {
		return time.Time{}, 0, false
	}
	prof, exists, perr := parseEmbeddedProvisioningProfile(filepath.Join(res.RunnerAppPath, "embedded.mobileprovision"))
	if !exists || perr != nil || prof.ExpirationDate.IsZero() {
		return time.Time{}, 0, false
	}
	return prof.ExpirationDate, ProfileDaysLeft(prof.ExpirationDate, time.Now()), true
}

func extractBundleLeafCertSHA1(ctx context.Context, bundlePath string) string {
	tmpDir, err := os.MkdirTemp("", "posse-leaf-cert-*")
	if err != nil {
		return ""
	}
	defer os.RemoveAll(tmpDir)
	prefix := filepath.Join(tmpDir, "cert")
	if err := exec.CommandContext(ctx, "codesign", "-d", "--extract-certificates="+prefix, bundlePath).Run(); err != nil {
		return ""
	}
	der, err := os.ReadFile(prefix + "0")
	if err != nil || len(der) == 0 {
		return ""
	}
	sum := sha1.Sum(der)
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

func locateBuildProducts(ddDir string) (xctestrunPath, runnerAppPath string, err error) {
	prodDir := filepath.Join(ddDir, "Build", "Products")
	matches, _ := filepath.Glob(filepath.Join(prodDir, "*.xctestrun"))
	if len(matches) == 0 {
		return "", "", errors.New("xcodebuild succeeded but no .xctestrun file was produced")
	}
	slices.Sort(matches)
	xctestrunPath = matches[len(matches)-1]
	runnerAppPath = filepath.Join(prodDir, "Release-iphoneos", "PosseIOSRunner-Runner.app")
	if fi, serr := os.Stat(runnerAppPath); serr != nil || !fi.IsDir() {
		return "", "", errors.New("xcodebuild succeeded but PosseIOSRunner-Runner.app was not found")
	}
	return xctestrunPath, runnerAppPath, nil
}

func resolveTeamCertSHA1(ctx context.Context, teamID string) string {
	ids, err := ListSigningIdentities(ctx)
	if err != nil {
		return ""
	}
	for _, id := range ids {
		if strings.EqualFold(id.TeamID, teamID) && id.SHA1 != "" {
			return id.SHA1
		}
	}
	return ""
}

func injectIconAndResign(ctx context.Context, srcDir, runnerApp, certSHA1 string) error {
	tmpDir, err := os.MkdirTemp("", "posse-runner-icon-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	partialPlist := filepath.Join(tmpDir, "partial.plist")
	entPlist := filepath.Join(tmpDir, "entitlements.plist")

	// 1. 提取原签名 entitlements，确保重签后 get-task-allow 与 application-identifier 完整保留。
	entOut, err := exec.CommandContext(ctx, "codesign", "-d", "--entitlements", ":-", "--xml", runnerApp).Output()
	if err != nil || len(bytes.TrimSpace(entOut)) == 0 {
		return fmt.Errorf("extract entitlements: %w", err)
	}
	if err := os.WriteFile(entPlist, entOut, 0o600); err != nil {
		return err
	}

	// 2. 编译 Assets.xcassets 中的琥珀 AppIcon 进 PosseIOSRunner-Runner.app。
	assetsPath := filepath.Join(srcDir, "Assets.xcassets")
	actoolCmd := exec.CommandContext(ctx, "xcrun", "actool",
		"--compile", runnerApp,
		"--platform", "iphoneos",
		"--minimum-deployment-target", "16.0",
		"--app-icon", "AppIcon",
		"--output-partial-info-plist", partialPlist,
		assetsPath,
	)
	if out, err := actoolCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("actool: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	// 3. 合并图标字段并写入显示名 "Posse Runner"（对路径加双引号兼容含空格的 TMPDIR）。
	infoPlist := filepath.Join(runnerApp, "Info.plist")
	_ = exec.CommandContext(ctx, "/usr/libexec/PlistBuddy", "-c", "Delete :CFBundleIcons", infoPlist).Run()
	_ = exec.CommandContext(ctx, "/usr/libexec/PlistBuddy", "-c", "Delete :CFBundleIcons~ipad", infoPlist).Run()
	mergeCmd := fmt.Sprintf("Merge \"%s\"", strings.ReplaceAll(partialPlist, "\"", "\\\""))
	if out, err := exec.CommandContext(ctx, "/usr/libexec/PlistBuddy", "-c", mergeCmd, infoPlist).CombinedOutput(); err != nil {
		return fmt.Errorf("PlistBuddy merge: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	_ = exec.CommandContext(ctx, "/usr/libexec/PlistBuddy", "-c", "Delete :CFBundleDisplayName", infoPlist).Run()
	if out, err := exec.CommandContext(ctx, "/usr/libexec/PlistBuddy", "-c", "Add :CFBundleDisplayName string Posse Runner", infoPlist).CombinedOutput(); err != nil {
		return fmt.Errorf("PlistBuddy display name: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	// 4. 用同一开发证书 SHA-1 与提取出的 entitlements 重签外层 -Runner.app（绝不加 --deep，保护内嵌 XCTest 框架原签名）。
	signCmd := exec.CommandContext(ctx, "codesign", "--force", "--sign", certSHA1, "--entitlements", entPlist, "--generate-entitlement-der", runnerApp)
	if out, err := signCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("codesign resign: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	verifyCmd := exec.CommandContext(ctx, "codesign", "--verify", "--deep", "--strict", runnerApp)
	if out, err := verifyCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("codesign verify: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ClassifyRunnerError 将 xcodebuild / CoreDevice / 签名常见错误精准归类为可操作的排障提示。
func ClassifyRunnerError(output string, fallbackErr error) *RunnerError {
	low := strings.ToLower(output)
	tail := tailLines(output, 8)
	switch {
	case strings.Contains(low, "developer mode") && (strings.Contains(low, "disabled") || strings.Contains(low, "not enabled") || strings.Contains(low, "enable developer mode") || strings.Contains(low, "does not have developer mode")):
		return &RunnerError{
			Code:    "developer_mode_disabled",
			Message: "Developer Mode is disabled on iPhone; enable it in Settings -> Privacy & Security -> Developer Mode",
			Detail:  tail,
		}
	case strings.Contains(low, "device is locked") || strings.Contains(low, "enter passcode") || strings.Contains(low, "passcode") || strings.Contains(low, "unpaired") || strings.Contains(low, "trust this computer"):
		return &RunnerError{
			Code:    "device_untrusted",
			Message: "iPhone is locked or does not trust this Mac; unlock it and tap Trust",
			Detail:  tail,
		}
	case strings.Contains(low, "not been explicitly trusted") || strings.Contains(low, "untrusted developer") || strings.Contains(low, "verify the developer") || strings.Contains(low, "code signature is not valid") || (strings.Contains(low, "provisioning profile") && strings.Contains(low, "trust")):
		return &RunnerError{
			Code:    "profile_untrusted",
			Message: "Runner developer profile is not trusted on iPhone; trust it in Settings -> General -> VPN & Device Management",
			Detail:  tail,
		}
	case strings.Contains(low, "maximum number of apps for free development") || strings.Contains(low, "3 apps") || (strings.Contains(low, "provisioning profile") && strings.Contains(low, "expired")):
		return &RunnerError{
			Code:    "free_account_limit",
			Message: "free Apple Developer profile expired (7-day limit) or reached the 3-app slot limit; remove unused dev apps or rebuild Runner",
			Detail:  tail,
		}
	case strings.Contains(low, "developer disk image") || strings.Contains(low, "personalized disk image") || strings.Contains(low, "(ddi)") || strings.Contains(low, "ddi services") || strings.Contains(low, "ddi is not"):
		return &RunnerError{
			Code:    "ddi_unavailable",
			Message: "iOS Developer Disk Image is not mounted; reconnect USB or update Xcode",
			Detail:  tail,
		}
	case strings.Contains(low, "no signing certificate") || strings.Contains(low, "requires a development team") || strings.Contains(low, "no profiles for"):
		return &RunnerError{
			Code:    "signing_required",
			Message: "signing failed; open Runner Setup to verify your Apple Team ID, bundle ID, and Xcode account login",
			Detail:  tail,
		}
	default:
		msg := "failed to build or launch PosseIOSRunner"
		if fallbackErr != nil && tail == "" {
			msg = fmt.Sprintf("%s: %v", msg, fallbackErr)
		} else if tail != "" {
			msg = fmt.Sprintf("%s: %s", msg, tail)
		}
		return &RunnerError{
			Code:    "runner_error",
			Message: msg,
			Detail:  tail,
		}
	}
}

func tailLines(s string, maxLines int) string {
	var clean []string
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if t != "" {
			clean = append(clean, t)
		}
	}
	if len(clean) == 0 {
		return ""
	}
	if len(clean) > maxLines {
		clean = clean[len(clean)-maxLines:]
	}
	return strings.Join(clean, " | ")
}
