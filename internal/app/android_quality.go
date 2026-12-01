package app

import (
	"math"
	"strconv"

	"github.com/egoist/mygo/ui"
	"posse/internal/androidmirror"
	"posse/locales"
)

type androidQuality struct {
	size, fps int
	mbps      float64
}
type androidQualityDraft struct {
	size, fps, mbps string
	invalid         bool
}

func (q androidQuality) effective() androidQuality {
	if q.mbps == 0 {
		return androidQuality{1280, 60, 8}
	}
	return q
}
func (q androidQuality) options() *androidmirror.VideoOptions {
	q = q.effective()
	return &androidmirror.VideoOptions{MaxSize: q.size, MaxFPS: q.fps, BitRate: int(math.Round(q.mbps * 1_000_000))}
}
func (a *app) applyAndroidQuality(s *androidMirrorStream, q androidQuality) {
	if !a.isAndroidStreamActive(s) || !s.request.current() {
		return
	}
	pref := a.state.AndroidMirrors[s.deviceID]
	pref.Size, pref.FPS, pref.Rate = &q.size, &q.fps, &q.mbps
	a.saveAndroidPreference(s.deviceID, pref)
	if a.win != nil && s.quality.effective() != q {
		a.reconnectAndroid(s)
	}
}
func (a *app) androidQualityMenu(m *popMenu, s *androidMirrorStream, msg locales.Messages) {
	m.Submenu(msg.AndroidQualitySettings(), func(m *popMenu) {
		current := s.quality.effective()
		for _, preset := range []struct {
			label string
			q     androidQuality
		}{
			{msg.AndroidQualityOriginal(), androidQuality{0, 0, 8}},
			{msg.AndroidQualitySharp(), androidQuality{1920, 60, 12}},
			{msg.AndroidQualityBalanced(), androidQuality{1280, 60, 8}},
			{msg.AndroidQualitySmooth(), androidQuality{960, 30, 4}},
		} {
			if m.Item(preset.label).Checked(current == preset.q).Chosen() {
				a.applyAndroidQuality(s, preset.q)
			}
		}
		m.Separator()
		if m.Item(msg.AndroidQualityCustom()).Chosen() {
			s.qualityDraft = &androidQualityDraft{size: strconv.Itoa(current.size), fps: strconv.Itoa(current.fps), mbps: strconv.FormatFloat(current.mbps, 'f', -1, 64)}
		}
		m.Separator()
		if m.Item(msg.AndroidMirrorPreferences()).Chosen() {
			a.editAndroidPreference(s, false)
		}
	})
}
func (a *app) androidQualityDialog(c *ui.Context, s *androidMirrorStream) {
	d := s.qualityDraft
	if d == nil {
		return
	}
	msg := L(c)
	open := true
	ui.Modal(c.Key(d), &open, func() {
		ui.Column(c).Width(sshAuthWidth()).Gap(pageGap).Children(func() {
			titleText(c, msg.AndroidQualityCustom(), fsTitle)
			for _, v := range []struct {
				label string
				field *string
			}{{msg.AndroidQualitySize(), &d.size}, {msg.AndroidQualityFPS(), &d.fps}, {msg.AndroidQualityRate(), &d.mbps}} {
				ui.Text(c, v.label).FontSize(fsSmall)
				fieldInput(c.Key(v.field), v.field, "").Label(v.label)
			}
			if d.invalid {
				ui.Text(c, msg.AndroidQualityInvalid()).FontSize(fsSmall).TextColor(c.Theme().Danger).Wrap()
			}
			ui.Row(c).Justify(ui.End).Gap(pageGap).Children(func() {
				if textButton(c, msg.CommonCancel()).Clicked() {
					open = false
				}
				if accentButton(c, msg.CommonSave()).Clicked() {
					q, ok := d.parse()
					if !ok {
						d.invalid = true
						return
					}
					open = false
					a.applyAndroidQuality(s, q)
				}
			})
		})
	})
	if !open {
		s.qualityDraft = nil
	}
}
func (d androidQualityDraft) parse() (androidQuality, bool) {
	size, e1 := strconv.Atoi(d.size)
	fps, e2 := strconv.Atoi(d.fps)
	rate, e3 := strconv.ParseFloat(d.mbps, 64)
	q := androidQuality{size, fps, rate}
	return q, e1 == nil && e2 == nil && e3 == nil && (size == 0 || size >= 128 && size <= 8192) && fps >= 0 && fps <= 240 && rate >= 0.1 && rate <= 100
}
