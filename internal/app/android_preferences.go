package app

import (
	"maps"
	"slices"
	"strconv"

	"github.com/egoist/mygo/ui"
	"posse/internal/androidmedia"
)

type androidPreference struct {
	Size      *int             `json:"size,omitempty"`
	FPS       *int             `json:"fps,omitempty"`
	Rate      *float64         `json:"mbps,omitempty"`
	Volume    *int             `json:"volume,omitempty"`
	Audio     *bool            `json:"play,omitempty"`
	Mute      *bool            `json:"mute,omitempty"`
	Feedback  *int             `json:"feedback,omitempty"`
	Clipboard *androidClipMode `json:"clipboard,omitempty"`
}

func (p androidPreference) quality() androidQuality { return androidQuality{*p.Size, *p.FPS, *p.Rate} }
func resolveAndroidPreference(prefs map[string]androidPreference, serial string) androidPreference {
	size, fps, rate, vol, play, mute, feedback := 1280, 60, 8.0, 100, false, false, feedbackAlways
	clipboard := clipOff
	p := androidPreference{&size, &fps, &rate, &vol, &play, &mute, &feedback, &clipboard}
	for _, k := range []string{"", serial} {
		v := prefs[k]
		if v.Size != nil && (*v.Size == 0 || *v.Size >= 128 && *v.Size <= 8192) {
			p.Size = v.Size
		}
		if v.FPS != nil && *v.FPS >= 0 && *v.FPS <= 240 {
			p.FPS = v.FPS
		}
		if v.Rate != nil && *v.Rate >= 0.1 && *v.Rate <= 100 {
			p.Rate = v.Rate
		}
		if v.Volume != nil && *v.Volume >= 0 && *v.Volume <= 100 {
			p.Volume = v.Volume
		}
		if v.Audio != nil {
			p.Audio = v.Audio
		}
		if v.Mute != nil {
			p.Mute = v.Mute
		}
		if v.Clipboard != nil && *v.Clipboard <= clipToMac {
			p.Clipboard = v.Clipboard
		}
		if v.Feedback != nil && *v.Feedback >= feedbackAlways && *v.Feedback <= feedbackOff {
			p.Feedback = v.Feedback
		}
	}
	return p
}
func (a *app) saveAndroidPreference(id string, p androidPreference) {
	// 已启动的设备连接和后台保存各自读取旧快照。
	m := maps.Clone(a.state.AndroidMirrors)
	if m == nil {
		m = make(map[string]androidPreference)
	}
	if p == (androidPreference{}) {
		delete(m, id)
	} else {
		m[id] = p
	}
	a.state.AndroidMirrors = m
	a.saveState()
}

type androidPreferenceForm struct {
	global     bool
	overrides  [8]bool
	video      androidQualityDraft
	volume     string
	play, mute bool
	feedback   int
	clipboard  androidClipMode
	err        string
}

func (a *app) editAndroidPreference(s *androidMirrorStream, global bool) {
	id := s.deviceID
	if global {
		id = ""
	}
	p := resolveAndroidPreference(a.state.AndroidMirrors, id)
	o := a.state.AndroidMirrors[id]
	s.settings = &androidPreferenceForm{
		global: global, overrides: [8]bool{o.Size != nil, o.FPS != nil, o.Rate != nil, o.Volume != nil, o.Audio != nil, o.Mute != nil, o.Feedback != nil, o.Clipboard != nil},
		video: androidQualityDraft{size: strconv.Itoa(*p.Size), fps: strconv.Itoa(*p.FPS), mbps: strconv.FormatFloat(*p.Rate, 'f', -1, 64)}, volume: strconv.Itoa(*p.Volume), play: *p.Audio, mute: *p.Mute, feedback: *p.Feedback, clipboard: *p.Clipboard,
	}
}
func (a *app) applyAndroidPreference(s *androidMirrorStream, id string, p androidPreference) {
	old := resolveAndroidPreference(a.state.AndroidMirrors, s.deviceID)
	a.saveAndroidPreference(id, p)
	next := resolveAndroidPreference(a.state.AndroidMirrors, s.deviceID)
	s.settings = nil
	if old.quality() != next.quality() && a.win != nil {
		a.reconnectAndroid(s)
		return
	}
	s.feedback.Store(int32(*next.Feedback))
	if *old.Clipboard != *next.Clipboard {
		a.setAndroidClipboardMode(s, *next.Clipboard)
	}
	if media := s.media.Load(); media != nil {
		media.SetVolume(*next.Volume)
		if *next.Audio != *old.Audio || *next.Mute != *old.Mute {
			a.runAndroidMedia(s, func(m *androidmedia.Media) error { return m.SetPlayback(*next.Audio && !*next.Mute) })
		}
	}
}
func (a *app) androidPreferenceDialog(c *ui.Context, s *androidMirrorStream) {
	f := s.settings
	if f == nil {
		return
	}
	if !f.global {
		inherited := resolveAndroidPreference(a.state.AndroidMirrors, "")
		if !f.overrides[0] {
			f.video.size = strconv.Itoa(*inherited.Size)
		}
		if !f.overrides[1] {
			f.video.fps = strconv.Itoa(*inherited.FPS)
		}
		if !f.overrides[2] {
			f.video.mbps = strconv.FormatFloat(*inherited.Rate, 'f', -1, 64)
		}
		if !f.overrides[3] {
			f.volume = strconv.Itoa(*inherited.Volume)
		}
		if !f.overrides[4] {
			f.play = *inherited.Audio
		}
		if !f.overrides[5] {
			f.mute = *inherited.Mute
		}
		if !f.overrides[6] {
			f.feedback = *inherited.Feedback
		}
		if !f.overrides[7] {
			f.clipboard = *inherited.Clipboard
		}
	}
	l := L(c)
	open := true
	ui.Modal(c.Key("mirror-device-preferences"), &open, func() {
		ui.Column(c).Width(targetDirectoryWidth()).Gap(pageGap).Children(func() {
			titleText(c, l.AndroidMirrorPreferences(), fsTitle)
			device, all := l.AndroidMirrorSettingsDevice(), l.AndroidMirrorSettingsDefault()
			scope := device
			if f.global {
				scope = all
			}
			if ui.Select(c.Key("scope"), &scope, []string{device, all}).Label(l.AndroidMirrorSettingsScope()).Changed() {
				a.editAndroidPreference(s, scope == all)
				return
			}
			row := func(index int, label string, field func(bool)) {
				ui.Row(c.Key(index)).FillWidth().Gap(pageGap).AlignItems(ui.Center).Children(func() {
					if !f.global {
						ui.Checkbox(c.Key("override"), &f.overrides[index], "").Label(l.AndroidMirrorOverrideField(label)).Tooltip(l.AndroidMirrorSettingsOverride())
					}
					ui.Text(c, label).FontSize(fsSmall).Grow(1)
					field(!f.global && !f.overrides[index])
				})
			}
			for i, x := range []struct {
				label string
				value *string
			}{{l.AndroidQualitySize(), &f.video.size}, {l.AndroidQualityFPS(), &f.video.fps}, {l.AndroidQualityRate(), &f.video.mbps}, {l.AndroidMirrorAudioVolume(), &f.volume}} {
				row(i, x.label, func(disabled bool) {
					fieldInputWidth(c.Key(x.value), x.value, "", buttonBox()*3).Label(x.label).Disabled(disabled)
				})
			}
			row(4, l.AndroidMirrorAudioStart(), func(disabled bool) {
				ui.Switch(c.Key("audio"), &f.play).Label(l.AndroidMirrorAudioStart()).Disabled(disabled)
			})
			row(5, l.AndroidMirrorAudioMute(), func(disabled bool) {
				ui.Switch(c.Key("mute"), &f.mute).Label(l.AndroidMirrorAudioMute()).Disabled(disabled)
			})
			row(6, l.AndroidToolsTouches(), func(disabled bool) {
				labels := []string{l.AndroidFeedbackAlways(), l.AndroidFeedbackRecord(), l.AndroidFeedbackOff()}
				value := labels[f.feedback]
				if ui.Select(c.Key("feedback"), &value, labels).Disabled(disabled).Changed() {
					if i := slices.Index(labels, value); i >= 0 {
						f.feedback = i
					}
				}
			})
			row(7, l.AndroidMirrorClipboardStart(), func(disabled bool) {
				labels := []string{l.AndroidClipOff(), l.AndroidClipBoth(), l.AndroidClipToAndroid(), l.AndroidClipToMac()}
				value := labels[f.clipboard]
				if ui.Select(c.Key("clip"), &value, labels).Disabled(disabled).Changed() {
					if i := slices.Index(labels, value); i >= 0 {
						f.clipboard = androidClipMode(i)
					}
				}
			})
			if f.err != "" {
				ui.Text(c, f.err).FontSize(fsSmall).TextColor(c.Theme().Danger).Wrap()
			}
			ui.Row(c).Gap(pageGap).Children(func() {
				id := s.deviceID
				if f.global {
					id = ""
				} else if textButton(c, l.AndroidMirrorSettingsClear()).Clicked() {
					a.applyAndroidPreference(s, id, androidPreference{})
					return
				}
				ui.Box(c).Grow(1)
				if textButton(c, l.CommonCancel()).Clicked() {
					open = false
				}
				if accentButton(c, l.CommonSave()).Clicked() {
					q, ok := f.video.parse()
					if !ok {
						f.err = l.AndroidQualityInvalid()
						return
					}
					vol, e := strconv.Atoi(f.volume)
					if e != nil || vol < 0 || vol > 100 {
						f.err = l.AndroidMirrorVolumeInvalid()
						return
					}
					var p androidPreference
					if f.global || f.overrides[0] {
						p.Size = &q.size
					}
					if f.global || f.overrides[1] {
						p.FPS = &q.fps
					}
					if f.global || f.overrides[2] {
						p.Rate = &q.mbps
					}
					if f.global || f.overrides[3] {
						p.Volume = &vol
					}
					if f.global || f.overrides[4] {
						p.Audio = &f.play
					}
					if f.global || f.overrides[5] {
						p.Mute = &f.mute
					}
					if f.global || f.overrides[6] {
						p.Feedback = &f.feedback
					}
					if f.global || f.overrides[7] {
						p.Clipboard = &f.clipboard
					}
					a.applyAndroidPreference(s, id, p)
				}
			})
		})
	})
	if !open {
		s.settings = nil
	}
}
