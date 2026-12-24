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
	"sync"
	"time"
)

// 官方插件目录元数据（主包不携带插件二进制，仅保留目录索引用于按需下载与未装提示）。
type OfficialEntry struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	Platforms      []string `json:"platforms"`
	CLICommands    []string `json:"cliCommands,omitempty"`
	Skills         []string `json:"skills,omitempty"`
	ManifestURL    string   `json:"manifestURL"`
	FallbackGitHub string   `json:"fallbackGitHub,omitempty"`
}

const (
	// OfficialGitHubRepo 是官方插件默认发布的 GitHub 仓库。
	OfficialGitHubRepo = "syanbo/posse"
	// OfficialBaseURL 是官方插件在 GitHub Releases 的默认按需下载基址。
	OfficialBaseURL = "https://github.com/" + OfficialGitHubRepo + "/releases/latest/download"
	OfficialAndroid = "posse.android"
	OfficialIOS     = "posse.ios"
)

// OfficialCatalog 返回当前版本支持的官方可选装插件列表（界面文案由 locales 按 ID 翻译）。
func OfficialCatalog() []OfficialEntry {
	return []OfficialEntry{
		{
			ID:             OfficialAndroid,
			Name:           "Android Device & Mirror",
			Description:    "Mirror Android screens, transfer files, manage Wi-Fi proxy/hotspot, and run posse android agent commands.",
			Platforms:      []string{"darwin"},
			CLICommands:    []string{"android"},
			Skills:         []string{"posse-android"},
			ManifestURL:    OfficialBaseURL + "/posse.android-manifest.json",
			FallbackGitHub: OfficialGitHubRepo,
		},
		{
			ID:             OfficialIOS,
			Name:           "iOS Simulator & Device",
			Description:    "Mirror, inspect with Vision OCR, and automate Xcode iOS Simulators and devices via posse ios.",
			Platforms:      []string{"darwin"},
			CLICommands:    []string{"ios"},
			Skills:         []string{"posse-ios"},
			ManifestURL:    OfficialBaseURL + "/posse.ios-manifest.json",
			FallbackGitHub: OfficialGitHubRepo,
		},
	}
}

// FindOfficialByCLI 判断未知顶层 CLI 命令是否属于某个官方未安装插件，供 CLI 输出安装引导。
func FindOfficialByCLI(cmd string) (OfficialEntry, bool) {
	for _, e := range OfficialCatalog() {
		if slices.Contains(e.CLICommands, cmd) {
			return e, true
		}
	}
	return OfficialEntry{}, false
}

// State 持久化保存在 $POSSE_HOME/plugins.json 中。
type State struct {
	Version int                    `json:"version"`
	Plugins map[string]*EntryState `json:"plugins,omitempty"`
}

// EntryState 记录单个已安装插件的启停、来源、能力确认与用户配置覆写。
type EntryState struct {
	Enabled              bool           `json:"enabled"`
	Source               string         `json:"source,omitempty"`     // "official", "local", "link", "github"
	LinkedFrom           string         `json:"linkedFrom,omitempty"` // 软链开发的原始路径
	InstalledAt          time.Time      `json:"installedAt,omitzero"`
	ApprovedCapabilities []string       `json:"approvedCapabilities,omitempty"`
	Settings             map[string]any `json:"settings,omitempty"`
}

// Installed 表示扫描并合并 plugins.json 后的完整插件视图。
type Installed struct {
	Manifest   Manifest
	Dir        string
	DataDir    string
	State      EntryState
	IsSymlink  bool
	LinkTarget string
	LoadErr    string
}

// EffectiveSettings 合并清单默认值与用户覆写值，并记录每个键的来源（用于 plugin dump）。
func (p Installed) EffectiveSettings() (values map[string]any, sources map[string]string) {
	values = make(map[string]any, len(p.Manifest.Contributes.Settings))
	sources = make(map[string]string, len(p.Manifest.Contributes.Settings))
	for _, spec := range p.Manifest.Contributes.Settings {
		if spec.Default != nil {
			values[spec.Key] = spec.Default
			sources[spec.Key] = "default"
		}
	}
	for k, v := range p.State.Settings {
		values[k] = v
		sources[k] = "plugins.json"
	}
	return values, sources
}

// Active 报告该插件当前是否可被激活（已启用、无清单错误、支持当前平台）。
func (p Installed) Active() bool {
	return p.LoadErr == "" && p.State.Enabled && p.Manifest.SupportsPlatform(runtime.GOOS)
}

// Registry 管理 $POSSE_HOME/plugins/ 与 $POSSE_HOME/plugins.json。
type Registry struct {
	home string
	mu   sync.RWMutex
	list []Installed
}

func PluginsDir(home string) string    { return filepath.Join(home, "plugins") }
func PluginDataDir(home string) string { return filepath.Join(home, "plugin-data") }
func PluginLogsDir(home string) string { return filepath.Join(home, "logs") }
func ScriptsDir(home string) string    { return filepath.Join(home, "scripts") }
func StatePath(home string) string     { return filepath.Join(home, "plugins.json") }

// NewRegistry 创建注册表并执行首次扫描（不启动任何插件子进程）。
func NewRegistry(home string) (*Registry, error) {
	r := &Registry{home: home}
	if err := r.Reload(); err != nil {
		return nil, err
	}
	return r, nil
}

// Home 返回绑定的 POSSE_HOME。
func (r *Registry) Home() string { return r.home }

// LoadState 读取 $POSSE_HOME/plugins.json；文件不存在时返回空 State。
func LoadState(home string) (State, error) {
	st := State{Version: 1, Plugins: map[string]*EntryState{}}
	data, err := os.ReadFile(StatePath(home))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, nil
		}
		return st, fmt.Errorf("read plugins.json: %w", err)
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return State{Version: 1, Plugins: map[string]*EntryState{}}, fmt.Errorf("parse plugins.json: %w", err)
	}
	if st.Plugins == nil {
		st.Plugins = map[string]*EntryState{}
	}
	if st.Version == 0 {
		st.Version = 1
	}
	return st, nil
}

// SaveState 原子写入 $POSSE_HOME/plugins.json。
func SaveState(home string, st State) error {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	if st.Version == 0 {
		st.Version = 1
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := StatePath(home) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, StatePath(home))
}

// Reload 重新扫描 $POSSE_HOME/plugins/ 与 plugins.json。
func (r *Registry) Reload() error {
	st, err := LoadState(r.home)
	if err != nil {
		// plugins.json 损坏时继续扫描磁盘上的插件，但把错误向上返回供调用方感知。
		st = State{Version: 1, Plugins: map[string]*EntryState{}}
	}
	pdir := PluginsDir(r.home)
	entries, readErr := os.ReadDir(pdir)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return fmt.Errorf("scan plugins directory: %w", readErr)
	}

	var out []Installed
	seenID := map[string]bool{}
	for _, de := range entries {
		name := de.Name()
		// 忽略隐藏目录与安装暂存目录（.staging-*）
		if strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(pdir, name)
		fi, lerr := os.Lstat(full)
		if lerr != nil {
			continue
		}
		isSym := fi.Mode()&os.ModeSymlink != 0
		var linkTarget string
		if isSym {
			linkTarget, _ = os.Readlink(full)
			statFi, serr := os.Stat(full)
			if serr != nil || !statFi.IsDir() {
				out = append(out, Installed{
					Manifest:   Manifest{ID: name, Name: name},
					Dir:        full,
					IsSymlink:  true,
					LinkTarget: linkTarget,
					LoadErr:    fmt.Sprintf("broken symlink target %q", linkTarget),
				})
				continue
			}
		} else if !fi.IsDir() {
			continue
		}

		m, merr := LoadManifest(full)
		if merr != nil {
			out = append(out, Installed{
				Manifest:   Manifest{ID: name, Name: name},
				Dir:        full,
				IsSymlink:  isSym,
				LinkTarget: linkTarget,
				LoadErr:    merr.Error(),
			})
			continue
		}
		if seenID[m.ID] {
			out = append(out, Installed{
				Manifest:   m,
				Dir:        full,
				IsSymlink:  isSym,
				LinkTarget: linkTarget,
				LoadErr:    fmt.Sprintf("duplicate plugin id %q", m.ID),
			})
			continue
		}
		seenID[m.ID] = true

		es := EntryState{Enabled: true, Source: "local"}
		if saved, ok := st.Plugins[m.ID]; ok && saved != nil {
			es = *saved
		} else if !IsOfficialID(m.ID) && m.EffectiveRuntimeType() != RuntimeNone {
			// 未在 plugins.json 中显式登记的第三方可执行插件默认禁用，需用户确认启用
			es.Enabled = false
		}
		if isSym && es.Source == "" {
			es.Source = "link"
		}
		out = append(out, Installed{
			Manifest:   m,
			Dir:        full,
			DataDir:    filepath.Join(PluginDataDir(r.home), m.ID),
			State:      es,
			IsSymlink:  isSym,
			LinkTarget: linkTarget,
		})
	}

	slices.SortFunc(out, func(a, b Installed) int {
		return strings.Compare(a.Manifest.ID, b.Manifest.ID)
	})

	r.mu.Lock()
	r.list = out
	r.mu.Unlock()
	return err
}

// List 返回所有已扫描插件的快照副本。
func (r *Registry) List() []Installed {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.list)
}

// Get 按 ID 查找已安装插件。
func (r *Registry) Get(id string) (Installed, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, p := range r.list {
		if p.Manifest.ID == id {
			return p, true
		}
	}
	return Installed{}, false
}

// FindByCLI 查找注册了指定顶层子命令且处于激活状态的插件。
func (r *Registry) FindByCLI(cmd string) (Installed, bool) {
	if ReservedCLICommands[cmd] {
		return Installed{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, p := range r.list {
		if !p.Active() {
			continue
		}
		for _, c := range p.Manifest.Contributes.CLI {
			if c.Name == cmd {
				return p, true
			}
		}
	}
	return Installed{}, false
}

// DeviceProviders 返回所有激活中的 L3 设备画布插件。
func (r *Registry) DeviceProviders() []Installed {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []Installed
	for _, p := range r.list {
		if p.Active() && p.Manifest.Contributes.DeviceProvider != nil {
			out = append(out, p)
		}
	}
	return out
}

// UpdateEntry 更新 plugins.json 中指定插件的状态并重载注册表。
func (r *Registry) UpdateEntry(id string, fn func(*EntryState)) error {
	st, err := LoadState(r.home)
	if err != nil {
		return err
	}
	es := st.Plugins[id]
	if es == nil {
		es = &EntryState{}
		st.Plugins[id] = es
	}
	fn(es)
	if err := SaveState(r.home, st); err != nil {
		return err
	}
	return r.Reload()
}

// RemoveEntry 从 plugins.json 删除条目并重载。
func (r *Registry) RemoveEntry(id string) error {
	st, err := LoadState(r.home)
	if err != nil {
		return err
	}
	delete(st.Plugins, id)
	if err := SaveState(r.home, st); err != nil {
		return err
	}
	return r.Reload()
}

// DumpEntry 是 `posse plugin dump` 的结构化输出，标明生效配置与来源。
type DumpEntry struct {
	ID               string            `json:"id"`
	Version          string            `json:"version"`
	Dir              string            `json:"dir"`
	Enabled          bool              `json:"enabled"`
	Active           bool              `json:"active"`
	Runtime          string            `json:"runtime"`
	Source           string            `json:"source,omitempty"`
	LinkTarget       string            `json:"linkTarget,omitempty"`
	HostCapabilities []string          `json:"hostCapabilities,omitempty"`
	Settings         map[string]any    `json:"settings,omitempty"`
	SettingSources   map[string]string `json:"settingSources,omitempty"`
	LoadErr          string            `json:"loadError,omitempty"`
}

// Dump 输出指定插件（id 为空时输出全部）的生效配置和来源诊断。
func (r *Registry) Dump(id string) []DumpEntry {
	var out []DumpEntry
	for _, p := range r.List() {
		if id != "" && p.Manifest.ID != id {
			continue
		}
		vals, srcs := p.EffectiveSettings()
		out = append(out, DumpEntry{
			ID:               p.Manifest.ID,
			Version:          p.Manifest.Version,
			Dir:              p.Dir,
			Enabled:          p.State.Enabled,
			Active:           p.Active(),
			Runtime:          p.Manifest.EffectiveRuntimeType(),
			Source:           p.State.Source,
			LinkTarget:       p.LinkTarget,
			HostCapabilities: p.Manifest.HostCapabilities,
			Settings:         vals,
			SettingSources:   srcs,
			LoadErr:          p.LoadErr,
		})
	}
	return out
}

// DoctorIssue 表示 `posse plugin doctor` 检查到的单条问题。
type DoctorIssue struct {
	PluginID string `json:"pluginId,omitempty"`
	Severity string `json:"severity"` // "error" or "warning"
	Message  string `json:"message"`
}

// Doctor 检查已安装插件清单、可执行文件、主题解析和 CLI 冲突。
func (r *Registry) Doctor() []DoctorIssue {
	var issues []DoctorIssue
	cliOwners := map[string]string{}
	for _, p := range r.List() {
		if p.LoadErr != "" {
			issues = append(issues, DoctorIssue{
				PluginID: p.Manifest.ID,
				Severity: "error",
				Message:  p.LoadErr,
			})
			continue
		}
		if !p.Manifest.SupportsPlatform(runtime.GOOS) {
			issues = append(issues, DoctorIssue{
				PluginID: p.Manifest.ID,
				Severity: "warning",
				Message:  fmt.Sprintf("plugin does not declare support for %s", runtime.GOOS),
			})
		}
		rt := p.Manifest.EffectiveRuntimeType()
		if rt != RuntimeNone {
			bin, err := ResolveInside(p.Dir, p.Manifest.Runtime.Command)
			if err != nil {
				issues = append(issues, DoctorIssue{PluginID: p.Manifest.ID, Severity: "error", Message: err.Error()})
			} else if fi, err := os.Stat(bin); err != nil {
				issues = append(issues, DoctorIssue{PluginID: p.Manifest.ID, Severity: "error", Message: fmt.Sprintf("runtime binary missing: %s", p.Manifest.Runtime.Command)})
			} else if fi.IsDir() || fi.Mode()&0o111 == 0 {
				issues = append(issues, DoctorIssue{PluginID: p.Manifest.ID, Severity: "error", Message: fmt.Sprintf("runtime binary is not executable: %s", p.Manifest.Runtime.Command)})
			}
		}
		for _, c := range p.Manifest.Contributes.CLI {
			if prev, exists := cliOwners[c.Name]; exists && p.Active() {
				issues = append(issues, DoctorIssue{
					PluginID: p.Manifest.ID,
					Severity: "warning",
					Message:  fmt.Sprintf("cli command %q conflicts with %s", c.Name, prev),
				})
			} else if p.Active() {
				cliOwners[c.Name] = p.Manifest.ID
			}
		}
		for _, th := range p.Manifest.Contributes.Themes {
			if _, warns, err := LoadThemeContribution(p.Dir, th); err != nil {
				issues = append(issues, DoctorIssue{
					PluginID: p.Manifest.ID,
					Severity: "error",
					Message:  fmt.Sprintf("theme %q: %v", th.ID, err),
				})
			} else {
				for _, w := range warns {
					issues = append(issues, DoctorIssue{
						PluginID: p.Manifest.ID,
						Severity: "warning",
						Message:  fmt.Sprintf("theme %q: %s", th.ID, w),
					})
				}
			}
		}
	}
	return issues
}
