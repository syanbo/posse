package androiddevice

import (
	"context"
	"encoding/json"
	"errors"
	"time"
	"unicode/utf8"
)

type HotspotConfig struct {
	SSID     string
	Password string
	Security string
	Band     string
	Enabled  bool
	expected *HotspotConfig
}

func (d Device) GetHotspot(ctx context.Context) (HotspotConfig, error) {
	return d.hotspotRequest(ctx, nil, false)
}

func (d Device) UpdateHotspot(ctx context.Context, cfg HotspotConfig, on bool) (HotspotConfig, error) {
	if !cfg.valid() {
		return HotspotConfig{}, errors.New("invalid Android hotspot settings")
	}
	return d.hotspotRequest(ctx, &cfg, on)
}

func (cfg HotspotConfig) valid() bool {
	if !utf8.ValidString(cfg.SSID) || len(cfg.SSID) < 1 || len(cfg.SSID) > 32 || !utf8.ValidString(cfg.Password) {
		return false
	}
	switch cfg.Band {
	case "auto", "2.4", "5", "6":
	default:
		return false
	}
	switch cfg.Security {
	case "open":
		return cfg.Password == ""
	case "wpa2", "transition":
		return len(cfg.Password) >= 8 && len(cfg.Password) <= 63
	case "wpa3":
		return len(cfg.Password) >= 1 && len(cfg.Password) <= 63
	}
	return false
}

func (d Device) hotspotRequest(ctx context.Context, config *HotspotConfig, on bool) (HotspotConfig, error) {
	var empty HotspotConfig
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var expected *HotspotConfig
	if config != nil {
		expected = config.expected
	}
	request, err := json.Marshal(struct {
		Config   *HotspotConfig
		Expected *HotspotConfig
		On       bool
	}{config, expected, on})
	if err != nil {
		return empty, err
	}
	out, err := d.runHelper(ctx, "Hotspot", append(request, '\n'))
	if err != nil {
		return empty, err
	}
	var reply struct {
		Config *HotspotConfig
		Error  string
	}
	if err := json.Unmarshal(out, &reply); err != nil {
		return empty, errors.New("Android hotspot controls are unavailable")
	}
	switch reply.Error {
	case "conflict":
		return empty, errors.New("Android hotspot settings changed; reopen the hotspot controls")
	case "permission":
		return empty, errors.New("Android denied hotspot permissions")
	case "rejected":
		return empty, errors.New("Android rejected the hotspot change")
	case "state":
		return empty, errors.New("Android could not confirm the hotspot state")
	case "unsupported":
		return empty, errors.New("Android hotspot controls are unavailable")
	}
	if reply.Error != "" || reply.Config == nil || !reply.Config.valid() {
		return empty, errors.New("Android hotspot controls are unavailable")
	}
	baseline := *reply.Config
	reply.Config.expected = &baseline
	return *reply.Config, nil
}
