package app

import (
	"cmp"
	"context"
	"os"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/collaboration"
	"posse/internal/errtext"
	"posse/internal/winkfold"
	"posse/locales"
)

// 个人资料：名字和头像跟着本机的安装身份走，所有讨论和配对的手机共用（常驻进程的 profile.get/set）。
// 头像文件在 $POSSE_HOME/avatars，按摘要命名，窗口直接读。

type profileData struct {
	ID, Name, Avatar string
	Rev              int64
	Pending          []struct{ Room, Title, Host, Reason string }
}

type profileState struct {
	info    profileData
	loaded  bool
	loading bool
	at      time.Time

	// 设置页里的草稿：改名、选了图（预览）、选了内置头像或要去掉头像，点保存才交给常驻进程
	name      string
	edited    bool
	pick      string
	avatarRef string
	preview   ui.ImageSource
	remove    bool
	picking   bool
	saving    bool
	picker    winkfoldPickerState
	err       string // 选图、保存失败：写在卡片里，侧栏底部的错误条离得太远，收起侧栏时还看不到
}

type avatarEntry struct {
	img     ui.ImageSource
	checked time.Time
}

// due 是该不该再读资料：读到过的隔 maxAge 再读（手机、CLI 可能改过）；没读到的（旧常驻进程不认）
// 至多 5 秒试一次，失败后界面重建不会每帧都发请求。
func (p *profileState) due(maxAge time.Duration) bool {
	if p.loading {
		return false
	}
	if !p.loaded {
		maxAge = min(maxAge, 5*time.Second)
	}
	return time.Since(p.at) >= maxAge
}

// loadProfile 在后台读一次资料；pending（还没同步到的讨论）靠设置页定时再读。
func (a *app) loadProfile() {
	if a.profile.loading || a.c == nil {
		return
	}
	a.profile.loading = true
	go func() {
		var r profileData
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := a.c.Call(ctx, "profile.get", nil, &r)
		cancel()
		a.update(func() {
			p := &a.profile
			p.loading, p.at = false, time.Now()
			if err != nil {
				return
			}
			p.info, p.loaded = r, true
			if !p.edited {
				p.name = r.Name
			}
		})
	}()
}

// selfAvatar 是自己的头像摘要，没读过或读得久了先去读。
func (a *app) selfAvatar() string {
	if a.profile.due(30 * time.Second) {
		a.loadProfile()
	}
	return a.profile.info.Avatar
}

// selfID 是自己的安装指纹（用于默认头像确定性分配）。
func (a *app) selfID(d *discDetail) string {
	if a.profile.loaded && a.profile.info.ID != "" {
		return a.profile.info.ID
	}
	if d != nil && d.collab != nil {
		return d.collab.Self
	}
	return ""
}

// selfName 是自己的名字（没有 ID 时作为默认头像兜底种子）。
func (a *app) selfName(d *discDetail) string {
	if a.profile.loaded {
		return a.profile.info.Name
	}
	if d != nil && d.collab != nil {
		return d.collab.SelfName
	}
	return ""
}

// avatarImage 读出头像：读到的一直缓存；还没有的（成员刚同步过来、头像还在取）隔几秒再看一次。
func (a *app) avatarImage(sha string) ui.ImageSource {
	if sha == "" {
		return nil
	}
	if a.avatars == nil {
		a.avatars = map[string]avatarEntry{}
	}
	e, ok := a.avatars[sha]
	if ok && (e.img != nil || time.Since(e.checked) < 3*time.Second) || a.home == "" {
		return e.img
	}
	e = avatarEntry{checked: time.Now()}
	if data, err := collaboration.ReadAvatar(a.home, sha); err == nil {
		if bm, err := ui.DecodeBitmap(data); err == nil {
			e.img = bm
		}
	}
	a.avatars[sha] = e
	return e.img
}

// personAvatar 画一个人的圆形头像：支持内置 Winkfold 引用、自定义上传 JPEG，未设置或待拉取时按 seed 画确定性 Winkfold 头像。
func (a *app) personAvatar(sha, seed, name string, size float32) {
	c := ui.Current()
	if it, ok := winkfold.ParseRef(sha); ok {
		winkfoldAvatarImage(it, size, full(size))
		return
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if img := a.avatarImage(sha); img != nil {
		ui.Image(img).Fit(ui.Cover).Style(s.Width(size), s.Height(size), s.Radius(full(size)), s.NoShrink(true))
		return
	}
	if sha != "" {
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(3 * time.Second)
	}
	winkfoldAvatarImage(winkfold.Default(winkfold.DefaultPackPerson, cmp.Or(seed, name)), size, full(size))
}

// profileSettings 是设置页「个人资料」：头像（预览、换、去掉）和名字，保存后各讨论一起更新。
func (a *app) profileSettings() {
	c := ui.Current()
	t, m := c.Theme(), L()
	p := &a.profile
	if p.due(5 * time.Second) {
		a.loadProfile()
	}
	if len(p.info.Pending) > 0 {
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(5 * time.Second)
	}
	settingsCard(m.SettingsProfileTitle(), m.SettingsProfileNote(), func() {
		ui.Row().Style(s.Gap(16), s.Align(s.Center)).Children(func() {
			size := tileLarge()
			name := strings.TrimSpace(p.name)
			seed := cmp.Or(p.info.ID, name)
			curRef := p.avatarRef
			if curRef == "" && !p.remove && p.preview == nil && winkfold.ValidRef(p.info.Avatar) {
				curRef = p.info.Avatar
			}
			winkfoldClickablePreview("profile-avatar-preview", full(size), m.AvatarPresetChoose(), p.saving, func() {
				p.picker.toggle(curRef, winkfold.DefaultPackPerson)
			}, func() {
				// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				switch {
				case p.preview != nil:
					ui.Image(p.preview).Fit(ui.Cover).Style(s.Width(size), s.Height(size), s.Radius(full(size)), s.NoShrink(true))
				case p.avatarRef != "":
					a.personAvatar(p.avatarRef, seed, name, size)
				case p.remove:
					a.personAvatar("", seed, name, size)
				default:
					a.personAvatar(p.info.Avatar, seed, name, size)
				}
			})
			ui.Column().Style(s.Gap(8), s.Grow(1), s.Shrink(1), s.MinWidth(0)).Children(func() {
				hasCustom := p.preview != nil || p.avatarRef != "" || (p.info.Avatar != "" && !p.remove)
				winkfoldActionBar(winkfoldActionOpts{
					key:         "profile",
					picker:      &p.picker,
					currentRef:  curRef,
					defaultPack: winkfold.DefaultPackPerson,
					pickLabel:   m.SettingsProfileChoose(),
					picking:     p.picking,
					disabled:    p.saving,
					hasCustom:   hasCustom,
					resetLabel:  m.SettingsProfileRemove(),
					dangerReset: true,
					onRandom: func(ref string) {
						p.avatarRef = ref
						p.pick, p.preview, p.remove, p.err = "", nil, false, ""
					},
					onPickImage: func() {
						p.picking = true
						go a.pickAvatar(m)
					},
					onReset: func() {
						p.pick, p.preview, p.avatarRef, p.remove = "", nil, "", true
					},
				})
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if p.preview != nil {
					ui.Text(m.SettingsProfileCrop()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
				}
			})
		})
		curRef := p.avatarRef
		if curRef == "" && !p.remove && p.preview == nil && winkfold.ValidRef(p.info.Avatar) {
			curRef = p.info.Avatar
		}
		winkfoldPickerPanel("profile-wf", &p.picker, curRef, winkfold.DefaultPackPerson, true, func(ref string) {
			p.avatarRef = ref
			p.pick, p.preview, p.remove, p.err = "", nil, false, ""
		})
		// 不用 settingsRow：窄的时候让输入框缩，标签不折成一字一行
		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.Text(m.SettingsProfileName()).Style(s.FontSize(fsBody), s.NoShrink(true))
			ui.Spacer()
			before := p.name
			// TODO(mygo 1.0): fieldInputSized no longer takes a context: give the key to the element it makes with .Key
			fieldInputSized(&p.name, m.SettingsProfileName(), sz(280), sz(120))
			if p.name != before {
				p.edited = true
			}
		})
		name := strings.TrimSpace(p.name)
		dirty := p.loaded && (name != p.info.Name || p.pick != "" || (p.avatarRef != "" && p.avatarRef != p.info.Avatar) || p.remove && p.info.Avatar != "")
		valid := name != "" && len([]rune(name)) <= 60
		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.Spacer()
			// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if dirty && valid && !p.saving && pressable(accentButton(m.CommonSave())).Clicked() {
				p.saving = true
				go a.saveProfile(name, p.avatarRef, p.pick, p.remove)
			}
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if p.err != "" {
			ui.Text(p.err).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
		}
		// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		for _, r := range p.info.Pending {
			reason := r.Reason
			switch reason {
			case "offline":
				reason = m.SettingsProfileOffline()
			case "unsupported":
				reason = m.SettingsProfileUnsupported()
			default:
				reason = errtext.Message(reason)
			}
			title := r.Title
			if title == "" {
				title = r.Host
			}
			ui.Text(m.SettingsProfilePending(title, reason)).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
		}
	})
}

// pickAvatar 选一张图做草稿：按常驻进程同样的裁法裁好给预览，保存时才真正换上。
func (a *app) pickAvatar(m locales.Messages) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: a.settingsDialogParent(), Title: m.SettingsProfilePickTitle(), ButtonLabel: m.SettingsProfileChoose(),
		Filters: []mygo.FileFilter{{Name: m.SettingsProfileImages(), Extensions: []string{"png", "jpg", "jpeg"}}}})
	var preview ui.ImageSource
	var path string
	if err == nil && len(paths) > 0 {
		path = paths[0]
		var data []byte
		if data, err = os.ReadFile(path); err == nil {
			if data, err = collaboration.NormalizeAvatar(data); err == nil {
				preview, err = ui.DecodeBitmap(data)
			}
		}
	}
	a.update(func() {
		p := &a.profile
		p.picking = false
		switch {
		case err != nil:
			p.err = m.SettingsProfileImageError()
		case preview != nil:
			p.pick, p.preview, p.avatarRef, p.remove, p.err = path, preview, "", false, ""
		}
	})
}

func (a *app) saveProfile(name, avatarRef, path string, remove bool) {
	params := map[string]any{"name": name, "avatar": avatarRef, "path": path, "remove": remove}
	var r profileData
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	err := a.c.Call(ctx, "profile.set", params, &r)
	cancel()
	a.update(func() {
		p := &a.profile
		p.saving = false
		if err != nil {
			p.err = errtext.Text(err)
			return
		}
		p.err = ""
		p.info, p.loaded, p.at = r, true, time.Now()
		p.name, p.edited, p.pick, p.avatarRef, p.preview, p.remove = r.Name, false, "", "", nil, false
		p.picker.open = false
	})
	a.refresh()
}
