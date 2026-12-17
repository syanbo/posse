package iosrunner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Config 保存用户配置的真机签名 Team、Bundle ID 与证书指纹。
type Config struct {
	TeamID   string `json:"teamId,omitempty"`
	BundleID string `json:"bundleId,omitempty"`
	CertSHA1 string `json:"certSha1,omitempty"`
	CertName string `json:"certName,omitempty"`
}

// DefaultDataDir 返回 Runner 构建缓存与配置存储目录（优先宿主注入的 POSSE_PLUGIN_DATA）。
func DefaultDataDir() string {
	if base := strings.TrimSpace(os.Getenv("POSSE_PLUGIN_DATA")); base != "" {
		return filepath.Join(base, "runner")
	}
	if cacheDir, err := os.UserCacheDir(); err == nil && cacheDir != "" {
		return filepath.Join(cacheDir, "posse-ios-runner")
	}
	return filepath.Join(os.TempDir(), "posse-ios-runner")
}

// DefaultBundleID 按 Apple Team ID 生成唯一默认包名，避免与他人的免费开发账号冲突。
func DefaultBundleID(teamID string) string {
	clean := strings.ToLower(strings.TrimSpace(teamID))
	if clean == "" {
		return "app.posse.iosrunner"
	}
	return "app.posse.iosrunner." + clean
}

// ValidateTeamID 校验 Apple Team ID 合法性（禁止空格、路径字符与前导短横线）。
func ValidateTeamID(teamID string) error {
	s := strings.TrimSpace(teamID)
	if len(s) < 6 || len(s) > 20 {
		return errors.New("invalid Apple Team ID")
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			return fmt.Errorf("invalid Apple Team ID %q", teamID)
		}
	}
	return nil
}

// ValidateBundleID 校验 iOS Bundle ID 合法性。
func ValidateBundleID(bundleID string) error {
	s := strings.TrimSpace(bundleID)
	if s == "" || strings.HasPrefix(s, "-") || strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") || strings.Contains(s, "..") {
		return fmt.Errorf("invalid bundle ID %q", bundleID)
	}
	if !strings.Contains(s, ".") {
		return fmt.Errorf("bundle ID %q must contain at least one dot", bundleID)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-'
		if !ok {
			return fmt.Errorf("invalid character in bundle ID %q", bundleID)
		}
	}
	return nil
}

func configPath(dataDir string) string {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = DefaultDataDir()
	}
	return filepath.Join(dataDir, "config.json")
}

// LoadConfig 读取持久化 Runner 签名配置；文件不存在时返回空配置。
func LoadConfig(dataDir string) (Config, error) {
	b, err := os.ReadFile(configPath(dataDir))
	if err != nil {
		if os.IsNotExist(err) {
			return Config{}, nil
		}
		return Config{}, err
	}
	var cfg Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// SaveConfig 将 Runner 签名配置以 0600 权限写入 0700 目录。
func SaveConfig(dataDir string, cfg Config) error {
	p := configPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o600)
}
