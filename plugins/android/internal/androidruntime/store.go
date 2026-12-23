package androidruntime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const stateSchemaVersion = 1

// QualityPreset 预设清晰度档位（对齐 AndroidMirror：原画 / 清晰 / 均衡 / 流畅 / 自定义）。
const (
	PresetOriginal = "original"
	PresetSharp    = "sharp"
	PresetBalanced = "balanced"
	PresetSmooth   = "smooth"
	PresetCustom   = "custom"
)

// ClipboardMode 剪贴板同步方向模式。
const (
	ClipboardBidirectional = "bidirectional"
	ClipboardSendOnly      = "send"
	ClipboardReceiveOnly   = "receive"
	ClipboardOff           = "off"
)

// MirrorPrefs 表示全局或单设备的投屏与交互偏好。
type MirrorPrefs struct {
	QualityPreset     string  `json:"qualityPreset"`
	MaxSize           int     `json:"maxSize"`
	FPS               int     `json:"fps"`
	BitrateMbps       float64 `json:"bitrateMbps"`
	Audio             bool    `json:"audio"`
	AudioVolume       int     `json:"audioVolume"`
	ClipboardMode     string  `json:"clipboardMode"`
	TouchFeedback     bool    `json:"touchFeedback"`
	ShowDeviceTouches bool    `json:"showDeviceTouches"`
	AutoReconnectWiFi bool    `json:"autoReconnectWifi"`
}

// DeviceOverride 允许按稳定设备 ID 覆盖部分偏好（零值指针表示继承全局）。
type DeviceOverride struct {
	QualityPreset     *string  `json:"qualityPreset,omitempty"`
	MaxSize           *int     `json:"maxSize,omitempty"`
	FPS               *int     `json:"fps,omitempty"`
	BitrateMbps       *float64 `json:"bitrateMbps,omitempty"`
	Audio             *bool    `json:"audio,omitempty"`
	AudioVolume       *int     `json:"audioVolume,omitempty"`
	ClipboardMode     *string  `json:"clipboardMode,omitempty"`
	TouchFeedback     *bool    `json:"touchFeedback,omitempty"`
	ShowDeviceTouches *bool    `json:"showDeviceTouches,omitempty"`
	AutoReconnectWiFi *bool    `json:"autoReconnectWifi,omitempty"`
}

// ManagedDevice 保存跨 USB 与无线连接稳定的设备身份、别名和离线历史。
type ManagedDevice struct {
	ManagedID      string `json:"managedId"`
	HardwareSerial string `json:"hardwareSerial,omitempty"`
	Alias          string `json:"alias,omitempty"`
	Model          string `json:"model,omitempty"`
	OSVersion      string `json:"osVersion,omitempty"`
	LastSerial     string `json:"lastSerial,omitempty"`
	LastKind       string `json:"lastKind,omitempty"`
	WirelessAddr   string `json:"wirelessAddr,omitempty"`
	LastSeen       int64  `json:"lastSeen,omitempty"`
}

// WirelessHistoryEntry 记录最近成功连接的无线 ADB 地址（绝不保存配对码）。
type WirelessHistoryEntry struct {
	Addr        string `json:"addr"`
	ManagedID   string `json:"managedId,omitempty"`
	DeviceName  string `json:"deviceName,omitempty"`
	LastUsed    int64  `json:"lastUsed"`
	AutoConnect bool   `json:"autoConnect,omitempty"`
}

// ThrottleBackup 记录开启弱网前设备原有的全局代理与绕过列表，供异常断开/重启后自动还原。
type ThrottleBackup struct {
	Port       int    `json:"port"`
	PrevProxy  string `json:"prevProxy"`
	PrevBypass string `json:"prevBypass,omitempty"`
	BypassSet  bool   `json:"bypassSet,omitempty"`
}

type persistedState struct {
	Version         int                       `json:"version"`
	Defaults        MirrorPrefs               `json:"defaults"`
	Devices         map[string]*ManagedDevice `json:"devices,omitempty"`
	Overrides       map[string]DeviceOverride `json:"overrides,omitempty"`
	WirelessHistory []WirelessHistoryEntry    `json:"wirelessHistory,omitempty"`
	ThrottleBackups map[string]ThrottleBackup `json:"throttleBackups,omitempty"`
}

// DefaultPrefs 返回默认全局偏好（默认「原画」：不限分辨率与帧率，8 Mbps）。
func DefaultPrefs() MirrorPrefs {
	return MirrorPrefs{
		QualityPreset:     PresetOriginal,
		MaxSize:           0,
		FPS:               0,
		BitrateMbps:       8,
		Audio:             false,
		AudioVolume:       100,
		ClipboardMode:     ClipboardBidirectional,
		TouchFeedback:     true,
		ShowDeviceTouches: false,
		AutoReconnectWiFi: false,
	}
}

// PresetValues 将画质预设转换为对应的 (maxSize, fps, bitrateMbps)。
func PresetValues(preset string) (maxSize int, fps int, bitrateMbps float64, ok bool) {
	switch preset {
	case PresetOriginal:
		return 0, 0, 8, true
	case PresetSharp:
		return 2560, 60, 16, true
	case PresetBalanced:
		return 1920, 60, 8, true
	case PresetSmooth:
		return 1280, 60, 4, true
	default:
		return 0, 0, 0, false
	}
}

// NormalizePrefs 校验并规整偏好值，非法值安全回退到默认区间。
func NormalizePrefs(p MirrorPrefs) MirrorPrefs {
	def := DefaultPrefs()
	if ms, f, br, ok := PresetValues(p.QualityPreset); ok {
		p.MaxSize, p.FPS, p.BitrateMbps = ms, f, br
	} else {
		p.QualityPreset = PresetCustom
		if p.MaxSize < 0 || p.MaxSize > 4096 {
			p.MaxSize = def.MaxSize
		}
		if p.FPS != 0 && (p.FPS < 15 || p.FPS > 120) {
			p.FPS = def.FPS
		}
		if p.BitrateMbps < 1 || p.BitrateMbps > 100 {
			p.BitrateMbps = def.BitrateMbps
		}
	}
	if p.AudioVolume < 0 || p.AudioVolume > 100 {
		p.AudioVolume = 100
	}
	switch p.ClipboardMode {
	case ClipboardBidirectional, ClipboardSendOnly, ClipboardReceiveOnly, ClipboardOff:
	default:
		p.ClipboardMode = ClipboardBidirectional
	}
	return p
}

// StableManagedID 由硬件序列号或唯一 ADB 标识生成稳定管理 ID。
func StableManagedID(hwSerial, fallbackSerial string) string {
	key := strings.TrimSpace(hwSerial)
	prefix := "hw:"
	if key == "" {
		key = strings.TrimSpace(fallbackSerial)
		prefix = "adb:"
	}
	sum := sha256.Sum256([]byte(prefix + key))
	return "and_" + hex.EncodeToString(sum[:8])
}

// Store 持久化插件全局设置、每设备覆盖、设备历史和无线地址历史。
type Store struct {
	mu    sync.RWMutex
	path  string
	state persistedState
}

func NewStore(dataDir string) *Store {
	st := &Store{
		state: persistedState{
			Version:   stateSchemaVersion,
			Defaults:  DefaultPrefs(),
			Devices:   map[string]*ManagedDevice{},
			Overrides: map[string]DeviceOverride{},
		},
	}
	if strings.TrimSpace(dataDir) != "" {
		st.path = filepath.Join(dataDir, "android-state.json")
		st.loadLocked()
	}
	return st
}

func (s *Store) loadLocked() {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var disk persistedState
	if err := json.Unmarshal(raw, &disk); err != nil {
		return
	}
	if disk.Version > stateSchemaVersion {
		// 未来版本数据保留安全回退，避免覆盖损坏用户配置。
		return
	}
	if disk.Devices == nil {
		disk.Devices = map[string]*ManagedDevice{}
	}
	if disk.Overrides == nil {
		disk.Overrides = map[string]DeviceOverride{}
	}
	disk.Defaults = NormalizePrefs(disk.Defaults)
	s.state = disk
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *Store) Defaults() MirrorPrefs {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state.Defaults
}

func (s *Store) SetDefaults(p MirrorPrefs) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Defaults = NormalizePrefs(p)
	return s.saveLocked()
}

// EffectivePrefs 合并全局默认与设备覆盖，返回指定设备实际生效的配置。
func (s *Store) EffectivePrefs(managedID string) (MirrorPrefs, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	eff := s.state.Defaults
	ov, hasOv := s.state.Overrides[managedID]
	if !hasOv {
		return eff, false
	}
	if ov.QualityPreset != nil {
		eff.QualityPreset = *ov.QualityPreset
		if ms, f, br, ok := PresetValues(eff.QualityPreset); ok {
			eff.MaxSize, eff.FPS, eff.BitrateMbps = ms, f, br
		}
	}
	if ov.MaxSize != nil {
		eff.MaxSize = *ov.MaxSize
	}
	if ov.FPS != nil {
		eff.FPS = *ov.FPS
	}
	if ov.BitrateMbps != nil {
		eff.BitrateMbps = *ov.BitrateMbps
	}
	if ov.Audio != nil {
		eff.Audio = *ov.Audio
	}
	if ov.AudioVolume != nil {
		eff.AudioVolume = *ov.AudioVolume
	}
	if ov.ClipboardMode != nil {
		eff.ClipboardMode = *ov.ClipboardMode
	}
	if ov.TouchFeedback != nil {
		eff.TouchFeedback = *ov.TouchFeedback
	}
	if ov.ShowDeviceTouches != nil {
		eff.ShowDeviceTouches = *ov.ShowDeviceTouches
	}
	if ov.AutoReconnectWiFi != nil {
		eff.AutoReconnectWiFi = *ov.AutoReconnectWiFi
	}
	return NormalizePrefs(eff), true
}

func (s *Store) SetDeviceOverride(managedID string, ov DeviceOverride) error {
	if managedID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Overrides[managedID] = ov
	return s.saveLocked()
}

func (s *Store) ClearDeviceOverride(managedID string) error {
	if managedID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.state.Overrides, managedID)
	return s.saveLocked()
}

func (s *Store) UpsertDevice(rec ManagedDevice) *ManagedDevice {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.state.Devices[rec.ManagedID]
	if !ok {
		copyRec := rec
		s.state.Devices[rec.ManagedID] = &copyRec
		_ = s.saveLocked()
		return &copyRec
	}
	if rec.HardwareSerial != "" {
		cur.HardwareSerial = rec.HardwareSerial
	}
	if rec.Model != "" {
		cur.Model = rec.Model
	}
	if rec.OSVersion != "" {
		cur.OSVersion = rec.OSVersion
	}
	if rec.LastSerial != "" {
		cur.LastSerial = rec.LastSerial
	}
	if rec.LastKind != "" {
		cur.LastKind = rec.LastKind
	}
	if rec.WirelessAddr != "" {
		cur.WirelessAddr = rec.WirelessAddr
	}
	if rec.LastSeen > 0 {
		cur.LastSeen = rec.LastSeen
	}
	_ = s.saveLocked()
	cp := *cur
	return &cp
}

func (s *Store) FindByHardwareSerial(hwSerial string) *ManagedDevice {
	if hwSerial == "" {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, d := range s.state.Devices {
		if d.HardwareSerial == hwSerial {
			cp := *d
			return &cp
		}
	}
	return nil
}

func (s *Store) FindByLastSerial(serial string) *ManagedDevice {
	if serial == "" {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, d := range s.state.Devices {
		if d.LastSerial == serial || d.WirelessAddr == serial {
			cp := *d
			return &cp
		}
	}
	return nil
}

func (s *Store) SetAlias(managedID, alias string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := s.state.Devices[managedID]; ok {
		d.Alias = strings.TrimSpace(alias)
		return s.saveLocked()
	}
	return nil
}

func (s *Store) DeleteDevice(managedID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.state.Devices, managedID)
	delete(s.state.Overrides, managedID)
	s.state.WirelessHistory = slices.DeleteFunc(s.state.WirelessHistory, func(e WirelessHistoryEntry) bool {
		return e.ManagedID == managedID
	})
	return s.saveLocked()
}

func (s *Store) AllDevices() []ManagedDevice {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]ManagedDevice, 0, len(s.state.Devices))
	for _, d := range s.state.Devices {
		out = append(out, *d)
	}
	return out
}

func (s *Store) RecordWireless(addr, managedID, deviceName string) error {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Unix()
	updated := false
	for i := range s.state.WirelessHistory {
		if s.state.WirelessHistory[i].Addr == addr {
			s.state.WirelessHistory[i].LastUsed = now
			if managedID != "" {
				s.state.WirelessHistory[i].ManagedID = managedID
			}
			if deviceName != "" {
				s.state.WirelessHistory[i].DeviceName = deviceName
			}
			updated = true
			break
		}
	}
	if !updated {
		s.state.WirelessHistory = append([]WirelessHistoryEntry{{
			Addr:       addr,
			ManagedID:  managedID,
			DeviceName: deviceName,
			LastUsed:   now,
		}}, s.state.WirelessHistory...)
		if len(s.state.WirelessHistory) > 12 {
			s.state.WirelessHistory = s.state.WirelessHistory[:12]
		}
	}
	return s.saveLocked()
}

func (s *Store) WirelessHistory() []WirelessHistoryEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]WirelessHistoryEntry, len(s.state.WirelessHistory))
	copy(out, s.state.WirelessHistory)
	return out
}

func (s *Store) RemoveWirelessHistory(addr string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.WirelessHistory = slices.DeleteFunc(s.state.WirelessHistory, func(e WirelessHistoryEntry) bool {
		return e.Addr == addr
	})
	return s.saveLocked()
}

func (s *Store) SaveThrottleBackup(managedID string, port int, prevProxy, prevBypass string, bypassSet bool) error {
	if managedID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.ThrottleBackups == nil {
		s.state.ThrottleBackups = map[string]ThrottleBackup{}
	}
	s.state.ThrottleBackups[managedID] = ThrottleBackup{
		Port:       port,
		PrevProxy:  prevProxy,
		PrevBypass: prevBypass,
		BypassSet:  bypassSet,
	}
	return s.saveLocked()
}

func (s *Store) GetThrottleBackup(managedID string) (ThrottleBackup, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	bk, ok := s.state.ThrottleBackups[managedID]
	return bk, ok
}

func (s *Store) ClearThrottleBackup(managedID string) error {
	if managedID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.state.ThrottleBackups[managedID]; !ok {
		return nil
	}
	delete(s.state.ThrottleBackups, managedID)
	return s.saveLocked()
}
