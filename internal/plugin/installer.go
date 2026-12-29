package plugin

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/netproxy"
)

const (
	downloadHeaderTimeout = 30 * time.Second
)

// manifestFetchTimeout 与 downloadStallTimeout 可由测试覆写以快速验证超时行为。
var (
	manifestFetchTimeout = 20 * time.Second
	downloadStallTimeout = 30 * time.Second
)

var defaultPluginClient = sync.OnceValue(func() *http.Client {
	tr := netproxy.Transport().Clone()
	tr.ResponseHeaderTimeout = downloadHeaderTimeout
	return &http.Client{Transport: tr}
})

func defaultPluginHTTPClient() *http.Client {
	return defaultPluginClient()
}

// copyWithStallTimeout 流式复制响应体；只要持续收到字节就不截断，连续 stall 无新数据时取消请求并归类为网络超时。
func copyWithStallTimeout(ctx context.Context, reqURL string, dst io.Writer, src io.Reader, cancel context.CancelCauseFunc, stall time.Duration) (int64, error) {
	if stall <= 0 {
		return io.Copy(dst, src)
	}
	timer := time.AfterFunc(stall, func() {
		cancel(context.DeadlineExceeded)
	})
	defer timer.Stop()
	buf := make([]byte, 32<<10)
	var total int64
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			timer.Reset(stall)
			nw, werr := dst.Write(buf[:n])
			total += int64(nw)
			if werr != nil {
				return total, werr
			}
			if nw != n {
				return total, io.ErrShortWrite
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return total, nil
			}
			if errors.Is(context.Cause(ctx), context.DeadlineExceeded) || errors.Is(rerr, context.DeadlineExceeded) {
				return total, &url.Error{Op: "Get", URL: reqURL, Err: context.DeadlineExceeded}
			}
			if errors.Is(rerr, context.Canceled) {
				return total, &url.Error{Op: "Get", URL: reqURL, Err: context.Canceled}
			}
			// 读响应体中途断流（TCP RST / 代理闪断 / UnexpectedEOF）显式归类为网络传输错误，
			// 避免绕过 *url.Error 分支透出未翻译的英文错误。
			var ue *url.Error
			if errors.As(rerr, &ue) {
				return total, rerr
			}
			return total, &url.Error{Op: "Get", URL: reqURL, Err: rerr}
		}
	}
}

// DefaultOfficialPublicKey 与 mygo.json 的 updates.publicKey 保持同源，用于验签官方 R2 插件清单。
const DefaultOfficialPublicKey = "XyNlKbJMuyckf118edk00zLSKEVR3mJWJAXEHNa34p8="

// ReleaseManifest 是发布在 GitHub Releases（https://github.com/syanbo/posse/releases/latest/download/<id>-manifest.json）
// 上的官方插件签名清单。
type ReleaseManifest struct {
	ID        string                  `json:"id"`
	Version   string                  `json:"version"`
	Assets    map[string]ReleaseAsset `json:"assets"` // key: "<os>-<arch>", e.g. "darwin-arm64"
	Signature string                  `json:"signature"`
}

type ReleaseAsset struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size,omitempty"`
}

// VerifyReleaseManifest 用 Ed25519 公钥校验官方插件清单签名，确保归档 URL 和 SHA-256 未被篡改。
func VerifyReleaseManifest(m ReleaseManifest, pub ed25519.PublicKey) error {
	if len(pub) != ed25519.PublicKeySize {
		return errors.New("invalid ed25519 public key")
	}
	if !ValidID(m.ID) || strings.TrimSpace(m.Version) == "" || len(m.Assets) == 0 {
		return errors.New("incomplete release manifest")
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(m.Signature))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("invalid release manifest signature encoding")
	}
	payload, err := canonicalReleasePayload(m)
	if err != nil {
		return err
	}
	if !ed25519.Verify(pub, payload, sig) {
		return errors.New("release manifest signature verification failed")
	}
	return nil
}

// SignReleaseManifest 供发布脚本签发官方插件清单。
func SignReleaseManifest(m *ReleaseManifest, priv ed25519.PrivateKey) error {
	if len(priv) != ed25519.PrivateKeySize {
		return errors.New("invalid ed25519 private key")
	}
	payload, err := canonicalReleasePayload(*m)
	if err != nil {
		return err
	}
	m.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, payload))
	return nil
}

func canonicalReleasePayload(m ReleaseManifest) ([]byte, error) {
	unsigned := struct {
		ID      string                  `json:"id"`
		Version string                  `json:"version"`
		Assets  map[string]ReleaseAsset `json:"assets"`
	}{ID: m.ID, Version: m.Version, Assets: m.Assets}
	return json.Marshal(unsigned)
}

// Link 将本地开发目录软链安装到 $POSSE_HOME/plugins/<id>，用于 `posse plugin link`。
func Link(reg *Registry, localDir string, stopBeforeReplace func(id string) error) (Installed, error) {
	abs, err := filepath.Abs(localDir)
	if err != nil {
		return Installed{}, err
	}
	m, err := LoadManifest(abs)
	if err != nil {
		return Installed{}, err
	}
	if stopBeforeReplace != nil {
		if err := stopBeforeReplace(m.ID); err != nil {
			return Installed{}, err
		}
	}
	pdir := PluginsDir(reg.Home())
	if err := os.MkdirAll(pdir, 0o700); err != nil {
		return Installed{}, err
	}
	dest := filepath.Join(pdir, m.ID)
	if err := os.RemoveAll(dest); err != nil {
		return Installed{}, err
	}
	if err := os.Symlink(abs, dest); err != nil {
		return Installed{}, err
	}
	if err := reg.UpdateEntry(m.ID, func(es *EntryState) {
		es.Enabled = true
		es.Source = "link"
		es.LinkedFrom = abs
		es.InstalledAt = time.Now().UTC()
		es.ApprovedCapabilities = append([]string{}, m.HostCapabilities...)
	}); err != nil {
		return Installed{}, err
	}
	p, _ := reg.Get(m.ID)
	return p, nil
}

// InstallFromDir 从本地目录复制安装插件（先校验清单，再停止旧进程，最后原子替换目录）。
func InstallFromDir(reg *Registry, srcDir, source string, stopBeforeReplace func(id string) error) (Installed, error) {
	abs, err := filepath.Abs(srcDir)
	if err != nil {
		return Installed{}, err
	}
	m, err := LoadManifest(abs)
	if err != nil {
		return Installed{}, err
	}
	pdir := PluginsDir(reg.Home())
	if err := os.MkdirAll(pdir, 0o700); err != nil {
		return Installed{}, err
	}
	stage, err := os.MkdirTemp(pdir, ".staging-"+m.ID+"-")
	if err != nil {
		return Installed{}, err
	}
	defer os.RemoveAll(stage)
	if err := copyDir(abs, stage); err != nil {
		return Installed{}, fmt.Errorf("stage plugin files: %w", err)
	}
	return commitStagedPlugin(reg, m, stage, source, stopBeforeReplace)
}

// InstallFromArchive 从本地 .tar.gz 或 .zip 归档安装插件（带路径穿越防护与 SHA-256 可选校验）。
func InstallFromArchive(reg *Registry, archivePath, expectedSHA256, source string, stopBeforeReplace func(id string) error) (Installed, error) {
	if expectedSHA256 != "" {
		got, err := fileSHA256(archivePath)
		if err != nil {
			return Installed{}, err
		}
		if !strings.EqualFold(got, strings.TrimSpace(expectedSHA256)) {
			return Installed{}, fmt.Errorf("archive sha256 mismatch: got %s, want %s", got, expectedSHA256)
		}
	}
	pdir := PluginsDir(reg.Home())
	if err := os.MkdirAll(pdir, 0o700); err != nil {
		return Installed{}, err
	}
	stage, err := os.MkdirTemp(pdir, ".staging-archive-")
	if err != nil {
		return Installed{}, err
	}
	defer os.RemoveAll(stage)

	lower := strings.ToLower(archivePath)
	switch {
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		if err := extractTarGz(archivePath, stage); err != nil {
			return Installed{}, err
		}
	case strings.HasSuffix(lower, ".zip"):
		if err := extractZip(archivePath, stage); err != nil {
			return Installed{}, err
		}
	default:
		return Installed{}, fmt.Errorf("unsupported plugin archive format: %s", filepath.Base(archivePath))
	}

	root := findPluginRootInStage(stage)
	if err := verifyExtractedSymlinks(root); err != nil {
		return Installed{}, err
	}
	m, err := LoadManifest(root)
	if err != nil {
		return Installed{}, err
	}
	return commitStagedPlugin(reg, m, root, source, stopBeforeReplace)
}

// CompareVersions 按语义化版本号比较 a 与 b（忽略前导 v；a > b 返回 1，相等返回 0，a < b 返回 -1）。
func CompareVersions(a, b string) int {
	parse := func(raw string) ([3]int, string) {
		s := strings.TrimSpace(raw)
		s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
		if idx := strings.IndexByte(s, '+'); idx >= 0 {
			s = s[:idx]
		}
		core, pre, _ := strings.Cut(s, "-")
		var nums [3]int
		parts := strings.Split(core, ".")
		for i := 0; i < len(parts) && i < 3; i++ {
			n, _ := strconv.Atoi(parts[i])
			nums[i] = n
		}
		return nums, pre
	}
	na, pa := parse(a)
	nb, pb := parse(b)
	for i := 0; i < 3; i++ {
		if na[i] != nb[i] {
			if na[i] > nb[i] {
				return 1
			}
			return -1
		}
	}
	// 相同主次修订号时，正式版高于预发布版；预发布号按 SemVer 2.0.0 逐段比较（纯数字段按数值比较）。
	switch {
	case pa == pb:
		return 0
	case pa == "":
		return 1
	case pb == "":
		return -1
	default:
		return comparePrerelease(pa, pb)
	}
}

func comparePrerelease(a, b string) int {
	sa := strings.Split(a, ".")
	sb := strings.Split(b, ".")
	n := min(len(sa), len(sb))
	for i := 0; i < n; i++ {
		if sa[i] == sb[i] {
			continue
		}
		na, erra := strconv.Atoi(sa[i])
		nb, errb := strconv.Atoi(sb[i])
		aNum := erra == nil && isAllDigits(sa[i])
		bNum := errb == nil && isAllDigits(sb[i])
		switch {
		case aNum && bNum:
			if na > nb {
				return 1
			}
			return -1
		case aNum && !bNum:
			return -1
		case !aNum && bNum:
			return 1
		case sa[i] > sb[i]:
			return 1
		default:
			return -1
		}
	}
	if len(sa) > len(sb) {
		return 1
	}
	if len(sa) < len(sb) {
		return -1
	}
	return 0
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// FetchOfficialManifest 拉取并 Ed25519 验签官方插件发布清单。
func FetchOfficialManifest(ctx context.Context, entry OfficialEntry, pubKeyB64 string, httpClient *http.Client) (ReleaseManifest, error) {
	if httpClient == nil {
		httpClient = defaultPluginHTTPClient()
	}
	if pubKeyB64 == "" {
		pubKeyB64 = DefaultOfficialPublicKey
	}
	rawPub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pubKeyB64))
	if err != nil || len(rawPub) != ed25519.PublicKeySize {
		return ReleaseManifest{}, errors.New("invalid official plugin public key")
	}
	fetchCtx, cancel := context.WithTimeout(ctx, manifestFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, entry.ManifestURL, nil)
	if err != nil {
		return ReleaseManifest{}, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return ReleaseManifest{}, fmt.Errorf("fetch plugin manifest: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ReleaseManifest{}, fmt.Errorf("fetch plugin manifest: http %d", resp.StatusCode)
	}
	var rm ReleaseManifest
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rm); err != nil {
		// 收到 200 后读取响应体阶段触发超时或断流，net/http 不会自动包 *url.Error；
		// 显式补包以免被 errtext 误判为常驻进程超时。
		switch {
		case errors.Is(err, context.DeadlineExceeded) || errors.Is(fetchCtx.Err(), context.DeadlineExceeded):
			return ReleaseManifest{}, fmt.Errorf("fetch plugin manifest: %w", &url.Error{Op: "Get", URL: entry.ManifestURL, Err: context.DeadlineExceeded})
		case errors.Is(err, context.Canceled) || errors.Is(fetchCtx.Err(), context.Canceled):
			return ReleaseManifest{}, fmt.Errorf("fetch plugin manifest: %w", &url.Error{Op: "Get", URL: entry.ManifestURL, Err: context.Canceled})
		case errors.Is(err, io.ErrUnexpectedEOF):
			return ReleaseManifest{}, fmt.Errorf("fetch plugin manifest: %w", &url.Error{Op: "Get", URL: entry.ManifestURL, Err: err})
		}
		var ne net.Error
		if errors.As(err, &ne) {
			return ReleaseManifest{}, fmt.Errorf("fetch plugin manifest: %w", &url.Error{Op: "Get", URL: entry.ManifestURL, Err: err})
		}
		return ReleaseManifest{}, fmt.Errorf("decode release manifest: %w", err)
	}
	if err := VerifyReleaseManifest(rm, ed25519.PublicKey(rawPub)); err != nil {
		return ReleaseManifest{}, err
	}
	if rm.ID != entry.ID {
		return ReleaseManifest{}, fmt.Errorf("release manifest id %q does not match %q", rm.ID, entry.ID)
	}
	return rm, nil
}

// CheckOfficialUpdates 并发检查已安装的官方插件（跳过 link 本地软链开发版）是否有已签名且适配当前平台的新版本。
func CheckOfficialUpdates(ctx context.Context, installed []Installed, catalog []OfficialEntry, pubKeyB64 string, httpClient *http.Client) (map[string]ReleaseManifest, error) {
	if len(catalog) == 0 {
		catalog = OfficialCatalog()
	}
	byID := make(map[string]OfficialEntry, len(catalog))
	for _, entry := range catalog {
		byID[entry.ID] = entry
	}
	platformKey := runtime.GOOS + "-" + runtime.GOARCH
	updates := map[string]ReleaseManifest{}
	var mu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup

	for _, p := range installed {
		if p.State.Source == "link" || p.IsSymlink {
			continue
		}
		entry, ok := byID[p.Manifest.ID]
		if !ok {
			continue
		}
		curVer := p.Manifest.Version
		wg.Add(1)
		go func(e OfficialEntry, cur string) {
			defer wg.Done()
			rm, err := FetchOfficialManifest(ctx, e, pubKeyB64, httpClient)
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
				return
			}
			if _, hasAsset := rm.Assets[platformKey]; !hasAsset {
				return
			}
			if CompareVersions(rm.Version, cur) > 0 {
				mu.Lock()
				updates[e.ID] = rm
				mu.Unlock()
			}
		}(entry, curVer)
	}
	wg.Wait()
	if len(updates) == 0 && firstErr != nil {
		return updates, firstErr
	}
	return updates, nil
}

// InstallOfficial 从官方发布签名清单（含 Ed25519 验签）按当前平台下载并安装官方插件。
func InstallOfficial(ctx context.Context, reg *Registry, entry OfficialEntry, pubKeyB64 string, httpClient *http.Client, stopBeforeReplace func(id string) error) (Installed, error) {
	if httpClient == nil {
		httpClient = defaultPluginHTTPClient()
	}
	rm, err := FetchOfficialManifest(ctx, entry, pubKeyB64, httpClient)
	if err != nil {
		return Installed{}, err
	}

	key := runtime.GOOS + "-" + runtime.GOARCH
	asset, ok := rm.Assets[key]
	if !ok {
		return Installed{}, fmt.Errorf("plugin %q has no release asset for %s", entry.ID, key)
	}
	if _, err := url.ParseRequestURI(asset.URL); err != nil {
		return Installed{}, fmt.Errorf("invalid asset url %q", asset.URL)
	}

	dlCtx, dlCancel := context.WithCancelCause(ctx)
	defer dlCancel(nil)
	dlReq, err := http.NewRequestWithContext(dlCtx, http.MethodGet, asset.URL, nil)
	if err != nil {
		return Installed{}, err
	}
	dlResp, err := httpClient.Do(dlReq)
	if err != nil {
		return Installed{}, fmt.Errorf("download plugin archive: %w", err)
	}
	defer dlResp.Body.Close()
	if dlResp.StatusCode != http.StatusOK {
		return Installed{}, fmt.Errorf("download plugin archive: http %d", dlResp.StatusCode)
	}

	ext := ".tar.gz"
	if strings.HasSuffix(strings.ToLower(asset.URL), ".zip") {
		ext = ".zip"
	}
	tmp, err := os.CreateTemp("", "posse-plugin-dl-*"+ext)
	if err != nil {
		return Installed{}, err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	h := sha256.New()
	if _, err := copyWithStallTimeout(dlCtx, asset.URL, io.MultiWriter(tmp, h), dlResp.Body, dlCancel, downloadStallTimeout); err != nil {
		tmp.Close()
		return Installed{}, fmt.Errorf("download plugin archive: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return Installed{}, err
	}
	gotHash := hex.EncodeToString(h.Sum(nil))
	if asset.SHA256 == "" || !strings.EqualFold(gotHash, strings.TrimSpace(asset.SHA256)) {
		return Installed{}, fmt.Errorf("downloaded archive sha256 mismatch: got %s, want %s", gotHash, asset.SHA256)
	}
	return InstallFromArchive(reg, tmpPath, asset.SHA256, "official", stopBeforeReplace)
}

// ResolveInstallURL 将用户输入的 GitHub 仓库简写（owner/repo）、GitHub 仓库链接或归档直链规整为可下载的归档 URL。
func ResolveInstallURL(raw string) (downloadURL, source string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", errors.New("enter a GitHub repo (owner/repo) or archive URL")
	}
	// 支持 owner/repo 简写（排除路径穿越与多段非法字符）
	if !strings.Contains(s, "://") {
		parts := strings.Split(strings.Trim(s, "/"), "/")
		if len(parts) == 2 && validGitHubSlug(parts[0]) && validGitHubSlug(parts[1]) {
			repo := strings.TrimSuffix(parts[1], ".git")
			return "https://github.com/" + parts[0] + "/" + repo + "/archive/HEAD.zip", "github", nil
		}
		return "", "", errors.New("enter owner/repo or an https:// archive URL")
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", "", errors.New("invalid plugin URL")
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && (host == "127.0.0.1" || host == "localhost")) {
		return "", "", errors.New("plugin URL must use https://")
	}
	lowerPath := strings.ToLower(u.Path)
	if strings.HasSuffix(lowerPath, ".zip") || strings.HasSuffix(lowerPath, ".tar.gz") || strings.HasSuffix(lowerPath, ".tgz") {
		src := "url"
		if host == "github.com" || strings.HasSuffix(host, ".githubusercontent.com") {
			src = "github"
		}
		return u.String(), src, nil
	}
	if host == "github.com" {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) >= 2 && validGitHubSlug(parts[0]) && validGitHubSlug(parts[1]) {
			repo := strings.TrimSuffix(parts[1], ".git")
			return "https://github.com/" + parts[0] + "/" + repo + "/archive/HEAD.zip", "github", nil
		}
	}
	return "", "", errors.New("URL must point to a GitHub repository or a .zip / .tar.gz archive")
}

func validGitHubSlug(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 100 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// InstallFromURL 从 GitHub 仓库或 https 压缩包链接下载并安装自定义插件（校验清单与解压路径穿越）。
func InstallFromURL(ctx context.Context, reg *Registry, rawURL string, httpClient *http.Client, stopBeforeReplace func(id string) error) (Installed, error) {
	dlURL, source, err := ResolveInstallURL(rawURL)
	if err != nil {
		return Installed{}, err
	}
	if httpClient == nil {
		httpClient = defaultPluginHTTPClient()
	}
	dlCtx, dlCancel := context.WithCancelCause(ctx)
	defer dlCancel(nil)
	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, dlURL, nil)
	if err != nil {
		return Installed{}, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return Installed{}, fmt.Errorf("download plugin archive: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Installed{}, fmt.Errorf("download plugin archive: http %d", resp.StatusCode)
	}

	ext := ".zip"
	lower := strings.ToLower(dlURL)
	if strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") {
		ext = ".tar.gz"
	}
	tmp, err := os.CreateTemp("", "posse-plugin-url-*"+ext)
	if err != nil {
		return Installed{}, err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	const maxBytes = 200 << 20
	if _, err := copyWithStallTimeout(dlCtx, dlURL, tmp, io.LimitReader(resp.Body, maxBytes), dlCancel, downloadStallTimeout); err != nil {
		tmp.Close()
		return Installed{}, fmt.Errorf("download plugin archive: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return Installed{}, err
	}
	return InstallFromArchive(reg, tmpPath, "", source, stopBeforeReplace)
}

func commitStagedPlugin(reg *Registry, m Manifest, stagedDir, source string, stopBeforeReplace func(id string) error) (Installed, error) {
	// 更新或替换目录前必须先停止旧插件进程，防运行中换包导致 macOS tccd 永久 EPERM。
	if stopBeforeReplace != nil {
		if err := stopBeforeReplace(m.ID); err != nil {
			return Installed{}, err
		}
	}
	pdir := PluginsDir(reg.Home())
	dest := filepath.Join(pdir, m.ID)
	backup := filepath.Join(pdir, ".backup-"+m.ID)
	_ = os.RemoveAll(backup)
	hadOld := false
	if _, err := os.Lstat(dest); err == nil {
		if err := os.Rename(dest, backup); err != nil {
			return Installed{}, fmt.Errorf("backup existing plugin: %w", err)
		}
		hadOld = true
	}
	if err := os.Rename(stagedDir, dest); err != nil {
		if hadOld {
			_ = os.Rename(backup, dest)
		}
		return Installed{}, fmt.Errorf("activate plugin directory: %w", err)
	}
	_ = os.RemoveAll(backup)

	if err := reg.UpdateEntry(m.ID, func(es *EntryState) {
		es.Enabled = true
		if source != "" {
			es.Source = source
		}
		es.LinkedFrom = ""
		es.InstalledAt = time.Now().UTC()
		es.ApprovedCapabilities = append([]string{}, m.HostCapabilities...)
	}); err != nil {
		return Installed{}, err
	}
	p, _ := reg.Get(m.ID)
	return p, nil
}

// InitTemplate 生成用户自定义插件脚手架（template: "theme" | "script" | "cli"）。
func InitTemplate(targetDir, id, template string) error {
	if !ValidID(id) {
		return fmt.Errorf("invalid plugin id %q", id)
	}
	if template == "" {
		template = "cli"
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return err
	}
	switch template {
	case "theme":
		m := Manifest{
			SchemaVersion: CurrentSchemaVersion,
			ID:            id,
			Name:          id,
			Version:       "0.1.0",
			Description:   "Custom Posse color theme",
			Runtime:       RuntimeSpec{Type: RuntimeNone},
			Contributes: Contributes{
				Themes: []ThemeContribution{
					{
						ID:         id + "-dark",
						Name:       id + " Dark",
						Appearance: "dark",
						Format:     "posse",
						Path:       "themes/dark.json",
					},
				},
			},
		}
		if err := writeJSONFile(filepath.Join(targetDir, ManifestFilename), m); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(targetDir, "themes"), 0o755); err != nil {
			return err
		}
		sample := `{
  "id": "` + id + `-dark",
  "name": "` + id + ` Dark",
  "appearance": "dark",
  "ui": {
    "background": "#1A1B26",
    "surface": "#24283B",
    "border": "#2F3549",
    "text": "#C0CAF5",
    "textMuted": "#787C99",
    "accent": "#7AA2F7",
    "danger": "#F7768E"
  },
  "palette": {
    "side": "#16161E",
    "canvas": "#13141C",
    "band": "#16161E",
    "raised": "#24283B",
    "code": "#16161E",
    "honey": "#E0AF68",
    "sage": "#9ECE6A"
  }
}
`
		return os.WriteFile(filepath.Join(targetDir, "themes", "dark.json"), []byte(sample), 0o644)

	case "script":
		scriptPath := filepath.Join(targetDir, id+".sh")
		body := "#!/usr/bin/env bash\n# @posse.title " + id + "\n# @posse.description Custom Posse script\n# @posse.mode output\nset -euo pipefail\necho \"Hello from " + id + " (workspace=${POSSE_WORKSPACE_ID:-none})\"\n"
		return os.WriteFile(scriptPath, []byte(body), 0o755)

	case "cli":
		cmdName := strings.ReplaceAll(id, ".", "-")
		m := Manifest{
			SchemaVersion: CurrentSchemaVersion,
			ID:            id,
			Name:          id,
			Version:       "0.1.0",
			Description:   "Custom Posse CLI plugin",
			Runtime: RuntimeSpec{
				Type:    RuntimeExec,
				Command: "bin/run.sh",
			},
			Contributes: Contributes{
				CLI: []CLICommand{{Name: cmdName, Summary: "Run " + id}},
			},
		}
		if err := writeJSONFile(filepath.Join(targetDir, ManifestFilename), m); err != nil {
			return err
		}
		binDir := filepath.Join(targetDir, "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			return err
		}
		body := "#!/usr/bin/env bash\nset -euo pipefail\nif [[ \"${POSSE_JSON:-0}\" == \"1\" ]]; then\n  printf '{\"plugin\":\"%s\",\"args\":%d}\\n' \"$POSSE_PLUGIN_ID\" \"$#\"\nelse\n  echo \"Hello from $POSSE_PLUGIN_ID: $*\"\nfi\n"
		return os.WriteFile(filepath.Join(binDir, "run.sh"), []byte(body), 0o755)

	default:
		return fmt.Errorf("unknown plugin template %q (want theme, script, or cli)", template)
	}
}

func writeJSONFile(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return os.WriteFile(path, b, 0o644)
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func findPluginRootInStage(stage string) string {
	if _, err := os.Stat(filepath.Join(stage, ManifestFilename)); err == nil {
		return stage
	}
	entries, err := os.ReadDir(stage)
	if err != nil {
		return stage
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && e.Name() != "__MACOSX" {
			dirs = append(dirs, filepath.Join(stage, e.Name()))
		}
	}
	if len(dirs) == 1 {
		if _, err := os.Stat(filepath.Join(dirs[0], ManifestFilename)); err == nil {
			return dirs[0]
		}
	}
	return stage
}

func extractTarGz(archivePath, dstDir string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("gzip open: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return verifyExtractedSymlinks(dstDir)
		}
		if err != nil {
			return fmt.Errorf("tar read: %w", err)
		}
		clean := filepath.Clean(hdr.Name)
		if clean == "." || clean == "" {
			continue
		}
		target, err := ResolveInside(dstDir, clean)
		if err != nil {
			return fmt.Errorf("archive path rejected: %w", err)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, os.FileMode(hdr.Mode)&0o777|0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			// 再次校验已创建父目录与目标本身不经由符号链接逃逸
			if _, err := ResolveInside(dstDir, clean); err != nil {
				return fmt.Errorf("archive path rejected: %w", err)
			}
			if info, err := os.Lstat(target); err == nil && info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("archive regular file %q collides with symlink", hdr.Name)
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)&0o777)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := validateArchiveSymlink(dstDir, clean, hdr.Linkname, hdr.Name); err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		case tar.TypeLink, tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
			return fmt.Errorf("archive entry %q has unsupported type %q", hdr.Name, hdr.Typeflag)
		}
	}
}

const maxArchiveSymlinkBytes = 4096

func isUnsafeSymlinkTarget(s string) bool {
	return s == "" || strings.ContainsRune(s, 0) || filepath.IsAbs(s) || filepath.VolumeName(s) != "" ||
		strings.HasPrefix(s, "/") || strings.HasPrefix(s, "\\")
}

// validateArchiveSymlink 在真实磁盘父目录解析完成后，按 POSIX 逐段规则验证符号链接目标不会逃逸解压根目录，
// 防御多层相对符号链接串联及 up/.. 词法折叠绕过（Tar-Slip / Zip-Slip）。
func validateArchiveSymlink(dstDir, cleanEntry, linkName, rawName string) error {
	if isUnsafeSymlinkTarget(linkName) {
		return fmt.Errorf("archive symlink %q points to unsafe path", rawName)
	}
	absRoot, err := filepath.Abs(dstDir)
	if err != nil {
		return err
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		realRoot = absRoot
	}
	// 解析归档条目父目录在磁盘上的真实位置，防止前序软链缩短实际深度后令后续相对 .. 逃逸。
	parent := filepath.Dir(filepath.Join(absRoot, cleanEntry))
	probe := parent
	var tail []string
	var realParent string
	for {
		if rp, err := filepath.EvalSymlinks(probe); err == nil {
			realParent = rp
			for i := len(tail) - 1; i >= 0; i-- {
				realParent = filepath.Join(realParent, tail[i])
			}
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("archive symlink %q parent invalid: %w", rawName, err)
		}
		p := filepath.Dir(probe)
		if p == probe {
			realParent = parent
			break
		}
		tail = append(tail, filepath.Base(probe))
		probe = p
	}
	if !pathWithinRoot(realRoot, realParent) {
		return fmt.Errorf("archive symlink %q parent escapes root", rawName)
	}
	return resolveSymlinkTargetInsideRoot(realRoot, realParent, linkName, rawName)
}

func pathWithinRoot(realRoot, p string) bool {
	rel, err := filepath.Rel(realRoot, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolveSymlinkTargetInsideRoot 按 POSIX 逐段语义解析相对软链目标：
// 绝不在展开已有软链之前调用 filepath.Clean 折叠 <name>/..，并限制跳转深度防止环路。
func resolveSymlinkTargetInsideRoot(realRoot, startDir, linkName, rawName string) error {
	if isUnsafeSymlinkTarget(linkName) {
		return fmt.Errorf("archive symlink %q points to unsafe path", rawName)
	}
	if !pathWithinRoot(realRoot, startDir) {
		return fmt.Errorf("archive symlink %q escapes root", rawName)
	}
	const maxSymlinkHops = 40
	cur := startDir
	hops := 0
	queue := strings.Split(filepath.ToSlash(linkName), "/")
	for len(queue) > 0 {
		seg := queue[0]
		queue = queue[1:]
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			if cur == realRoot {
				return fmt.Errorf("archive symlink %q escapes root", rawName)
			}
			cur = filepath.Dir(cur)
			if !pathWithinRoot(realRoot, cur) {
				return fmt.Errorf("archive symlink %q escapes root", rawName)
			}
			continue
		}
		next := filepath.Join(cur, seg)
		fi, err := os.Lstat(next)
		if err == nil && fi.Mode()&os.ModeSymlink != 0 {
			hops++
			if hops > maxSymlinkHops {
				return fmt.Errorf("archive symlink %q exceeds max hop limit", rawName)
			}
			subTarget, rerr := os.Readlink(next)
			if rerr != nil || isUnsafeSymlinkTarget(subTarget) {
				return fmt.Errorf("archive symlink %q references unsafe symlink", rawName)
			}
			subSegs := strings.Split(filepath.ToSlash(subTarget), "/")
			nextQueue := make([]string, 0, len(subSegs)+len(queue))
			nextQueue = append(nextQueue, subSegs...)
			nextQueue = append(nextQueue, queue...)
			queue = nextQueue
			continue
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("archive symlink %q target invalid: %w", rawName, err)
		}
		cur = next
	}
	if !pathWithinRoot(realRoot, cur) {
		return fmt.Errorf("archive symlink %q escapes root", rawName)
	}
	return nil
}

// verifyExtractedSymlinks 在归档解压完成或切换插件根目录后全树复核所有符号链接，
// 拦截倒序前向引用软链（先写 escape -> up/..，后写 up -> ..）以及单顶层目录提升后的相对越界。
func verifyExtractedSymlinks(rootDir string) error {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return err
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		realRoot = absRoot
	}
	return filepath.WalkDir(realRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink == 0 {
			return nil
		}
		linkName, rerr := os.Readlink(path)
		if rerr != nil {
			return rerr
		}
		rel, _ := filepath.Rel(realRoot, path)
		return resolveSymlinkTargetInsideRoot(realRoot, filepath.Dir(path), linkName, rel)
	})
}

func extractZip(archivePath, dstDir string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("zip open: %w", err)
	}
	defer zr.Close()
	for _, zf := range zr.File {
		clean := filepath.Clean(zf.Name)
		if clean == "." || clean == "" {
			continue
		}
		target, err := ResolveInside(dstDir, clean)
		if err != nil {
			return fmt.Errorf("archive path rejected: %w", err)
		}
		if zf.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if zf.Mode()&os.ModeSymlink != 0 {
			rc, err := zf.Open()
			if err != nil {
				return err
			}
			linkBytes, err := io.ReadAll(io.LimitReader(rc, maxArchiveSymlinkBytes+1))
			rc.Close()
			if err != nil {
				return err
			}
			if len(linkBytes) > maxArchiveSymlinkBytes {
				return fmt.Errorf("archive symlink %q target exceeds %d bytes", zf.Name, maxArchiveSymlinkBytes)
			}
			linkName := string(linkBytes)
			if err := validateArchiveSymlink(dstDir, clean, linkName, zf.Name); err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(linkName, target); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if _, err := ResolveInside(dstDir, clean); err != nil {
			return fmt.Errorf("archive path rejected: %w", err)
		}
		if info, err := os.Lstat(target); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("zip regular file %q collides with symlink", zf.Name)
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		mode := zf.Mode() & 0o777
		if mode == 0 {
			mode = 0o644
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			rc.Close()
			return err
		}
		_, copyErr := io.Copy(out, rc)
		rc.Close()
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return verifyExtractedSymlinks(dstDir)
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dst, rel)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode()&0o777)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode()&0o777)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
}
