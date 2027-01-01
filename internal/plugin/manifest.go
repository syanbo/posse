// Package plugin implements Posse's plugin host: manifest loading, registry,
// L0 themes/skills, L1 scripts/CLI, L3 SHM frame rings, and socketpair RPC supervision.
package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const (
	// CurrentSchemaVersion 是当前支持的 plugin.json 格式版本。
	CurrentSchemaVersion = 1
	// ProtocolVersion 是宿主与 rpc 插件之间的双向协议版本。
	ProtocolVersion = 1
	// ManifestFilename 是插件根目录下的标准清单文件名。
	ManifestFilename = "plugin.json"
)

// RuntimeType 描述插件的执行形态。
const (
	RuntimeNone = "none" // L0 纯静态资源（主题、技能）
	RuntimeExec = "exec" // L1 按次执行的可执行程序或脚本
	RuntimeRPC  = "rpc"  // L3/常驻按需激活的 Socketpair 双向 JSON-RPC 子进程
)

// HostCapability 是宿主可强制门禁的受控能力（不虚构 OS 无法拦截的伪沙箱权限）。
const (
	CapTerminalWrite = "terminal.write"
	CapSurfaceSHM    = "surface.shm"
	CapAgentControl  = "agent.control"
)

var validCapabilities = map[string]bool{
	CapTerminalWrite: true,
	CapSurfaceSHM:    true,
	CapAgentControl:  true,
}

// ReservedCLICommands 是 Posse 内置一级命令保留字，禁止任何插件覆盖或劫持。
var ReservedCLICommands = map[string]bool{
	"app":        true,
	"config":     true,
	"open":       true,
	"daemon":     true,
	"desk":       true,
	"direct":     true,
	"remote":     true,
	"server":     true,
	"project":    true,
	"workspace":  true,
	"trace":      true,
	"terminal":   true,
	"task":       true,
	"schedule":   true,
	"bot":        true,
	"role":       true,
	"discussion": true,
	"collab":     true,
	"profile":    true,
	"session":    true,
	"snippets":   true,
	"history":    true,
	"mobile":     true,
	"lark":       true,
	"usage":      true,
	"hook":       true,
	"statusline": true,
	"agent":      true,
	"sandbox":    true,
	"web":        true,
	"plugin":     true,
	"theme":      true,
	"run":        true,
	"help":       true,
	"version":    true,
}

// Manifest 是 plugin.json 的静态声明结构。
type Manifest struct {
	SchemaVersion    int         `json:"schemaVersion"`
	ID               string      `json:"id"`
	Name             string      `json:"name"`
	NameZh           string      `json:"nameZh,omitempty"`
	Version          string      `json:"version"`
	Description      string      `json:"description,omitempty"`
	DescriptionZh    string      `json:"descriptionZh,omitempty"`
	Author           string      `json:"author,omitempty"`
	Homepage         string      `json:"homepage,omitempty"`
	MinPosseVersion  string      `json:"minPosseVersion,omitempty"`
	Platforms        []string    `json:"platforms,omitempty"`
	Runtime          RuntimeSpec `json:"runtime,omitzero"`
	Activation       []string    `json:"activation,omitempty"`
	HostCapabilities []string    `json:"hostCapabilities,omitempty"`
	Contributes      Contributes `json:"contributes,omitzero"`
}

// RuntimeSpec 定义插件的运行方式与守护策略。
type RuntimeSpec struct {
	Type           string   `json:"type,omitempty"`
	Command        string   `json:"command,omitempty"`
	Args           []string `json:"args,omitempty"`
	Disclaim       bool     `json:"disclaim,omitempty"`
	IdleTimeoutSec int      `json:"idleTimeoutSec,omitempty"`
	RestartPolicy  string   `json:"restartPolicy,omitempty"`
}

// Contributes 声明插件向宿主贡献的所有静态与动态扩展点。
type Contributes struct {
	CLI            []CLICommand          `json:"cli,omitempty"`
	Skills         []string              `json:"skills,omitempty"`
	Themes         []ThemeContribution   `json:"themes,omitempty"`
	Commands       []CommandContribution `json:"commands,omitempty"`
	DeviceProvider *DeviceProviderSpec   `json:"deviceProvider,omitempty"`
	Settings       []SettingSpec         `json:"settings,omitempty"`
}

// CLICommand 声明插件注册的 `posse <name>` 顶层子命令。
type CLICommand struct {
	Name    string `json:"name"`
	Summary string `json:"summary,omitempty"`
}

// ThemeContribution 声明插件提供的静态主题文件。
type ThemeContribution struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	NameZh     string `json:"nameZh,omitempty"`
	Appearance string `json:"appearance"`       // "dark" 或 "light"
	Format     string `json:"format,omitempty"` // "posse"（默认）或 "vscode"
	Path       string `json:"path"`             // 相对插件根目录的 JSON 文件路径
}

// CommandContribution 声明命令面板动作。
type CommandContribution struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	TitleZh     string `json:"titleZh,omitempty"`
	Description string `json:"description,omitempty"`
	Mode        string `json:"mode,omitempty"` // "no-view"（默认）或 "surface"
}

// DeviceProviderSpec 声明 L3 设备画布提供者元数据。
type DeviceProviderSpec struct {
	Platform        string `json:"platform"` // "android", "ios", etc.
	Title           string `json:"title"`
	TitleZh         string `json:"titleZh,omitempty"`
	Icon            string `json:"icon,omitempty"`
	SupportsHotplug bool   `json:"supportsHotplug,omitempty"`
	SupportsHold    bool   `json:"supportsHold,omitempty"`
}

// SettingSpec 定义静态 Schema 配置项，在“设置 → 插件”自动渲染，无需启动插件进程。
type SettingSpec struct {
	Key         string   `json:"key"`
	Title       string   `json:"title"`
	TitleZh     string   `json:"titleZh,omitempty"`
	Description string   `json:"description,omitempty"`
	Type        string   `json:"type"` // "string", "number", "bool", "select"
	Options     []any    `json:"options,omitempty"`
	Default     any      `json:"default,omitempty"`
	Min         *float64 `json:"min,omitempty"`
	Max         *float64 `json:"max,omitempty"`
}

// EffectiveRuntimeType 返回补齐默认值后的运行类型。
func (m Manifest) EffectiveRuntimeType() string {
	if m.Runtime.Type != "" {
		return m.Runtime.Type
	}
	if strings.TrimSpace(m.Runtime.Command) != "" {
		return RuntimeExec
	}
	return RuntimeNone
}

// SupportsPlatform 报告清单是否支持目标 GOOS（空表示全平台支持）。
func (m Manifest) SupportsPlatform(goos string) bool {
	if len(m.Platforms) == 0 {
		return true
	}
	if goos == "" {
		goos = runtime.GOOS
	}
	return slices.Contains(m.Platforms, goos)
}

// DisplayName 按界面语言选择展示名。
func (m Manifest) DisplayName(zh bool) string {
	if zh && strings.TrimSpace(m.NameZh) != "" {
		return m.NameZh
	}
	return m.Name
}

// DisplayDescription 按界面语言选择简介。
func (m Manifest) DisplayDescription(zh bool) string {
	if zh && strings.TrimSpace(m.DescriptionZh) != "" {
		return m.DescriptionZh
	}
	return m.Description
}

// IsOfficial 报告插件 ID 是否属于官方命名空间。
func IsOfficialID(id string) bool {
	return strings.HasPrefix(id, "posse.")
}

// ValidID 校验插件 ID 格式：小写字母、数字、`-`、`.`，长度 3..64，首尾为字母或数字。
func ValidID(id string) bool {
	if len(id) < 3 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		isSep := c == '-' || c == '.'
		if !isAlnum && !isSep {
			return false
		}
		if (i == 0 || i == len(id)-1) && !isAlnum {
			return false
		}
		if isSep && i > 0 && (id[i-1] == '-' || id[i-1] == '.') {
			return false
		}
	}
	return true
}

// LoadManifest 读取并校验插件根目录下的 plugin.json。
func LoadManifest(pluginDir string) (Manifest, error) {
	path := filepath.Join(pluginDir, ManifestFilename)
	data, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, fmt.Errorf("read %s: %w", ManifestFilename, err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, fmt.Errorf("parse %s: %w", ManifestFilename, err)
	}
	if err := m.Validate(pluginDir); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// Validate 校验清单字段合法性与目录越界保护。pluginDir 可为空（仅做纯字段校验）。
func (m Manifest) Validate(pluginDir string) error {
	if m.SchemaVersion != CurrentSchemaVersion {
		return fmt.Errorf("unsupported plugin schemaVersion %d (want %d)", m.SchemaVersion, CurrentSchemaVersion)
	}
	if !ValidID(m.ID) {
		return fmt.Errorf("invalid plugin id %q", m.ID)
	}
	if strings.TrimSpace(m.Name) == "" {
		return fmt.Errorf("plugin %q missing name", m.ID)
	}
	if strings.TrimSpace(m.Version) == "" {
		return fmt.Errorf("plugin %q missing version", m.ID)
	}

	rt := m.EffectiveRuntimeType()
	switch rt {
	case RuntimeNone:
		if m.Runtime.Command != "" {
			return fmt.Errorf("plugin %q with runtime.type=none must not set runtime.command", m.ID)
		}
	case RuntimeExec, RuntimeRPC:
		if strings.TrimSpace(m.Runtime.Command) == "" {
			return fmt.Errorf("plugin %q with runtime.type=%s requires runtime.command", m.ID, rt)
		}
		if err := validateRelativePath(m.Runtime.Command, "runtime.command"); err != nil {
			return fmt.Errorf("plugin %q: %w", m.ID, err)
		}
		if m.Runtime.Disclaim {
			// 仅独立签名 .app 包允许 disclaim，防止裸二进制/解释器触发 TCC 归属错乱
			if !strings.Contains(filepath.ToSlash(m.Runtime.Command), ".app/Contents/MacOS/") {
				return fmt.Errorf("plugin %q: runtime.disclaim requires a signed .app bundle executable", m.ID)
			}
		}
	default:
		return fmt.Errorf("plugin %q: unsupported runtime.type %q", m.ID, rt)
	}

	if m.Runtime.RestartPolicy != "" && m.Runtime.RestartPolicy != "never" && m.Runtime.RestartPolicy != "on-failure" {
		return fmt.Errorf("plugin %q: unsupported runtime.restartPolicy %q", m.ID, m.Runtime.RestartPolicy)
	}

	for _, capName := range m.HostCapabilities {
		if !validCapabilities[capName] {
			return fmt.Errorf("plugin %q: unknown hostCapability %q", m.ID, capName)
		}
	}

	cliSeen := map[string]bool{}
	for _, c := range m.Contributes.CLI {
		name := strings.TrimSpace(c.Name)
		if name == "" || strings.ContainsAny(name, " \t\n/") {
			return fmt.Errorf("plugin %q: invalid cli command name %q", m.ID, c.Name)
		}
		if ReservedCLICommands[name] {
			return fmt.Errorf("plugin %q: cli command %q is reserved by Posse", m.ID, name)
		}
		if cliSeen[name] {
			return fmt.Errorf("plugin %q: duplicate cli command %q", m.ID, name)
		}
		cliSeen[name] = true
		if rt == RuntimeNone {
			return fmt.Errorf("plugin %q: contributes.cli requires an executable runtime", m.ID)
		}
	}

	for _, sk := range m.Contributes.Skills {
		if err := validateRelativePath(sk, "contributes.skills"); err != nil {
			return fmt.Errorf("plugin %q: %w", m.ID, err)
		}
	}

	themeSeen := map[string]bool{}
	for _, th := range m.Contributes.Themes {
		if strings.TrimSpace(th.ID) == "" || strings.TrimSpace(th.Name) == "" {
			return fmt.Errorf("plugin %q: theme entry requires id and name", m.ID)
		}
		if themeSeen[th.ID] {
			return fmt.Errorf("plugin %q: duplicate theme id %q", m.ID, th.ID)
		}
		themeSeen[th.ID] = true
		if th.Appearance != "dark" && th.Appearance != "light" {
			return fmt.Errorf("plugin %q: theme %q appearance must be dark or light", m.ID, th.ID)
		}
		if th.Format != "" && th.Format != "posse" && th.Format != "vscode" && th.Format != "ghostty" && th.Format != "iterm2" {
			return fmt.Errorf("plugin %q: theme %q unsupported format %q", m.ID, th.ID, th.Format)
		}
		if err := validateRelativePath(th.Path, "contributes.themes.path"); err != nil {
			return fmt.Errorf("plugin %q: %w", m.ID, err)
		}
	}

	if dp := m.Contributes.DeviceProvider; dp != nil {
		if strings.TrimSpace(dp.Platform) == "" || strings.TrimSpace(dp.Title) == "" {
			return fmt.Errorf("plugin %q: deviceProvider requires platform and title", m.ID)
		}
		if rt != RuntimeRPC {
			return fmt.Errorf("plugin %q: deviceProvider requires runtime.type=rpc", m.ID)
		}
	}

	settingSeen := map[string]bool{}
	for _, s := range m.Contributes.Settings {
		if strings.TrimSpace(s.Key) == "" || strings.TrimSpace(s.Title) == "" {
			return fmt.Errorf("plugin %q: setting requires key and title", m.ID)
		}
		if settingSeen[s.Key] {
			return fmt.Errorf("plugin %q: duplicate setting key %q", m.ID, s.Key)
		}
		settingSeen[s.Key] = true
		switch s.Type {
		case "string", "number", "bool", "select":
		default:
			return fmt.Errorf("plugin %q: setting %q unsupported type %q", m.ID, s.Key, s.Type)
		}
	}

	if pluginDir != "" && rt != RuntimeNone {
		if _, err := ResolveInside(pluginDir, m.Runtime.Command); err != nil {
			return fmt.Errorf("plugin %q: %w", m.ID, err)
		}
	}
	return nil
}

// validateRelativePath 确保清单中的路径是纯相对路径且不含 `..` 逃逸。
func validateRelativePath(p, field string) error {
	p = strings.TrimSpace(p)
	if p == "" {
		return fmt.Errorf("%s is empty", field)
	}
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") {
		return fmt.Errorf("%s must be relative: %q", field, p)
	}
	clean := filepath.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%s escapes plugin root: %q", field, p)
	}
	return nil
}

// ResolveInside 将相对路径解析到 root 目录之内，并验证解析后的真实路径不逃逸出 root。
func ResolveInside(root, rel string) (string, error) {
	if err := validateRelativePath(rel, "path"); err != nil {
		return "", err
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	joined := filepath.Join(absRoot, filepath.Clean(rel))
	r, err := filepath.Rel(absRoot, joined)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes root", rel)
	}
	// 校验解析后的真实路径不逃逸出插件目录（开发期整个插件目录本身可以是软链，因此先解析 root）。
	// 即使 root 或目标尚不存在（如解压新文件或新软链），都按最深已存在父目录一致做 EvalSymlinks，
	// 防止前序软链将新建路径导向根目录之外，同时保证 macOS /var -> /private/var 前缀一致。
	realRoot, err := evalPathPrefix(absRoot)
	if err != nil {
		return "", fmt.Errorf("resolve root %q: %w", absRoot, err)
	}
	realTarget, err := evalPathPrefix(joined)
	if err != nil {
		return "", fmt.Errorf("resolve path %q: %w", rel, err)
	}
	relReal, err := filepath.Rel(realRoot, realTarget)
	if err != nil || relReal == ".." || strings.HasPrefix(relReal, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("symlink %q escapes plugin root", rel)
	}
	return joined, nil
}

// evalPathPrefix 解析路径中已存在前缀的真实路径（含符号链接）并拼回尚未创建的尾段。
func evalPathPrefix(path string) (string, error) {
	probe := path
	var tail []string
	for {
		realProbe, err := filepath.EvalSymlinks(probe)
		if err == nil {
			out := realProbe
			for i := len(tail) - 1; i >= 0; i-- {
				out = filepath.Join(out, tail[i])
			}
			return out, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return path, nil
		}
		tail = append(tail, filepath.Base(probe))
		probe = parent
	}
}
