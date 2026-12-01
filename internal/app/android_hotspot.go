package app

import (
	"context"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"posse/internal/androiddevice"
	"posse/internal/errtext"
)

type androidHotspotDraft struct {
	config androiddevice.HotspotConfig
	qr     *ui.Bitmap
}

func hotspotWiFiCode(cfg androiddevice.HotspotConfig) string {
	if !cfg.Enabled || cfg.SSID == "" {
		return ""
	}
	security := map[string]string{"open": "nopass", "wpa2": "WPA", "transition": "WPA", "wpa3": "SAE"}[cfg.Security]
	if security == "" || security != "nopass" && cfg.Password == "" {
		return ""
	}
	escape := strings.NewReplacer(`\`, `\\`, ";", `\;`, ",", `\,`, ":", `\:`, `"`, `\"`)
	code := "WIFI:T:" + security + ";S:" + escape.Replace(cfg.SSID) + ";"
	if security != "nopass" {
		code += "P:" + escape.Replace(cfg.Password) + ";"
	}
	return code + ";"
}

func (t *androidDeviceTools) showHotspot(cfg androiddevice.HotspotConfig) {
	t.hotspot = androidHotspotDraft{config: cfg}
	if code := hotspotWiFiCode(cfg); code != "" {
		if img, err := qrImage(code); err == nil {
			t.hotspot.qr = ui.NewBitmap(img)
		}
	}
	t.loaded = true
}

func (a *app) openAndroidHotspot(s *androidMirrorStream) {
	s.tools.close()
	s.tools.page = "hotspot"
	a.deviceJob(s, func(ctx context.Context, d androiddevice.Device) (func(), error) {
		cfg, err := d.GetHotspot(ctx)
		return func() { s.tools.showHotspot(cfg) }, err
	})
}

func (a *app) androidHotspotDialog(c *ui.Context, s *androidMirrorStream) {
	t := &s.tools
	if !a.canUseDeviceTools(s) {
		t.close()
		return
	}
	l := L(c)
	open := true
	ui.Modal(c.Key("android-hotspot"), &open, func() {
		ui.Column(c).Width(targetDirectoryWidth()).Gap(pageGap).Children(func() {
			titleText(c, l.AndroidToolsHotspot(), fsTitle)
			busy := t.busy != nil
			if t.loaded {
				cfg := &t.hotspot.config
				status, action := l.AndroidHotspotOff(), l.AndroidHotspotEnable()
				if cfg.Enabled {
					status, action = l.AndroidHotspotOn(), l.AndroidHotspotDisable()
				}
				ui.Text(c, status).FontSize(fsBody)
				locked := busy || cfg.Enabled
				ui.Text(c, l.AndroidHotspotName()).FontSize(fsSmall)
				fieldInput(c, &cfg.SSID, l.AndroidHotspotName()).Disabled(locked)
				selectOption := func(label string, value *string, values, labels []string) {
					selected := ""
					if i := slices.Index(values, *value); i >= 0 {
						selected = labels[i]
					}
					ui.Row(c).Gap(pageGap).AlignItems(ui.Center).Children(func() {
						ui.Text(c, label).FontSize(fsSmall)
						if ui.Select(c.Key(label), &selected, labels).Label(label).Disabled(locked).Changed() {
							if i := slices.Index(labels, selected); i >= 0 {
								*value = values[i]
							}
						}
					})
				}
				selectOption(l.AndroidHotspotSecurity(), &cfg.Security, []string{"open", "wpa2", "transition", "wpa3"}, []string{l.AndroidHotspotOpen(), "WPA2", "WPA2/WPA3", "WPA3"})
				if cfg.Security != "open" {
					ui.Text(c, l.AndroidHotspotPassword()).FontSize(fsSmall)
					fieldInput(c, &cfg.Password, l.AndroidHotspotPassword()).Password().Disabled(locked)
				}
				selectOption(l.AndroidHotspotBand(), &cfg.Band, []string{"auto", "2.4", "5", "6"}, []string{l.AndroidHotspotAuto(), "2.4 GHz", "5 GHz", "6 GHz"})
				if t.hotspot.qr != nil {
					ui.Row(c).Gap(pageGap).AlignItems(ui.Center).Children(func() {
						side := targetDirectoryHeight() / 2
						ui.Image(c, t.hotspot.qr).Size(side, side)
						ui.Text(c, l.AndroidHotspotShare()).FontSize(fsSmall)
					})
				}
				if accentButton(c, action).Disabled(busy).Clicked() {
					request := *cfg
					if request.Security == "open" {
						request.Password = ""
					}
					a.deviceJob(s, func(ctx context.Context, d androiddevice.Device) (func(), error) {
						updated, err := d.UpdateHotspot(ctx, request, !request.Enabled)
						return func() { t.showHotspot(updated) }, err
					})
				}
			}
			if busy {
				ui.Text(c, l.AndroidToolsTransferring()).FontSize(fsSmall)
			}
			if t.err != nil {
				ui.Text(c, errtext.Text(t.err)).FontSize(fsSmall).TextColor(c.Theme().Danger).Wrap()
				ui.Text(c, l.AndroidHotspotUnsupported()).FontSize(fsSmall).Wrap()
			}
			ui.Row(c).Gap(pageGap).Children(func() {
				if textButton(c, l.AndroidHotspotPhoneSettings()).Disabled(busy).Clicked() {
					a.deviceJob(s, func(ctx context.Context, d androiddevice.Device) (func(), error) {
						return t.close, d.Hotspot(ctx)
					})
				}
				ui.Box(c).Grow(1)
				if textButton(c, l.CommonRefresh()).Disabled(busy).Clicked() {
					a.openAndroidHotspot(s)
				}
				if textButton(c, l.CommonClose()).Clicked() {
					open = false
				}
			})
		})
	})
	if !open {
		t.close()
	}
}
