package app

import (
	"context"
	"path"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"posse/internal/androidassets"
	"posse/internal/androiddevice"
	"posse/internal/androidmirror"
	"posse/internal/errtext"
	"posse/locales"
)

type androidDeviceTools struct {
	proxySnapshot                   androiddevice.WiFiProxy
	hotspot                         androidHotspotDraft
	page, dir, search               string
	proxy                           androiddevice.Proxy
	proxyOn, localProxy, showSystem bool
	proxyCandidates                 []androiddevice.Proxy
	installed                       []androiddevice.InstallResult
	apps                            []androiddevice.App
	rows                            []androiddevice.Entry
	list                            ui.ListState
	busy                            context.CancelFunc
	serial                          uint64
	err                             error
	loaded, touches                 bool
}

func (t *androidDeviceTools) close() {
	if t.busy != nil {
		t.busy()
	}
	*t = androidDeviceTools{serial: t.serial + 1}
}

func (a *app) canUseDeviceTools(s *androidMirrorStream) bool {
	return s != nil && a.isAndroidStreamActive(s) && s.ready && s.err == nil && s.control && !s.agent && s.deviceID != "" && s.request.canWrite() && s.visible(a)
}

type androidDeviceJob func(context.Context, androiddevice.Device) (func(), error)

func (a *app) deviceJob(s *androidMirrorStream, fn androidDeviceJob) {
	t := &s.tools
	if !a.canUseDeviceTools(s) || t.busy != nil {
		return
	}
	ctx, cancel := context.WithCancel(a.windowContext())
	t.serial++
	serial, epoch, id := t.serial, s.writerEpoch.Load(), s.deviceID
	t.busy, t.err = cancel, nil
	go func() {
		defer cancel()
		go func() {
			select {
			case <-s.done:
				cancel()
			case <-ctx.Done():
			}
		}()
		adb, server, err := androidassets.Paths()
		var done func()
		if err == nil && ctx.Err() == nil && s.writerEpoch.Load() == epoch && s.request.canWrite() {
			done, err = fn(ctx, androiddevice.Device{Bridge: androidmirror.Client{ADBPath: adb, ServerPath: server}, Serial: id})
		}
		a.updateAndroid(s, func() {
			if t.serial != serial || s.writerEpoch.Load() != epoch || !a.canUseDeviceTools(s) {
				s.dropBusy = false
				return
			}
			t.busy = nil
			s.dropBusy = false
			if err != nil {
				if t.page != "" {
					t.err = err
				} else {
					a.err = errtext.Text(err)
				}
				return
			}
			if done != nil {
				done()
			}
		})
	}()
}

func (a *app) openDeviceTool(s *androidMirrorStream, page string) {
	s.tools.close()
	t := &s.tools
	t.page = page
	switch page {
	case "apps":
		t.showSystem = true
		a.refreshDeviceApps(s)
	case "files":
		a.browseDeviceDirectory(s, "/sdcard")
	case "proxy":
		a.refreshDeviceProxy(s)
	case "touch":
		a.deviceJob(s, func(ctx context.Context, d androiddevice.Device) (func(), error) {
			current, err := d.Touches(ctx)
			return func() { t.touches = current; t.loaded = true }, err
		})
	}
}

func (a *app) browseDeviceDirectory(s *androidMirrorStream, dir string) {
	t := &s.tools
	a.deviceJob(s, func(ctx context.Context, d androiddevice.Device) (func(), error) {
		rows, err := d.Files(ctx, dir)
		return func() {
			if dir != t.dir {
				t.search = ""
			}
			t.dir, t.rows, t.loaded = dir, rows, true
			t.list = ui.ListState{}
		}, err
	})
}

func (a *app) pickAndroidFiles(s *androidMirrorStream, show func() ([]string, error), done func([]string)) {
	if !a.canUseDeviceTools(s) {
		return
	}
	seq, epoch := s.tools.serial, s.writerEpoch.Load()
	var panelErr error
	a.inDialog(func() []string {
		files, err := show()
		panelErr = err
		return files
	}, func(files []string) {
		if s.tools.serial != seq || s.writerEpoch.Load() != epoch || !a.canUseDeviceTools(s) {
			return
		}
		if panelErr != nil {
			a.err = errtext.Text(panelErr)
			return
		}
		if len(files) > 0 && files[0] != "" {
			done(files)
		}
	})
}

func (a *app) openDeviceFile(s *androidMirrorStream, x androiddevice.Entry, l locales.Messages) {
	full := path.Join(s.tools.dir, x.Name)
	if x.Directory {
		a.browseDeviceDirectory(s, full)
		return
	}
	a.pickAndroidFiles(s, func() ([]string, error) {
		f, err := saveDialog(mygo.SaveDialogOptions{Parent: s.hostWindow(a), Title: l.FilesDownload(), DefaultPath: x.Name, CreateDirectories: true})
		return []string{f}, err
	}, func(files []string) {
		dst := files[0]
		a.deviceJob(s, func(ctx context.Context, d androiddevice.Device) (func(), error) {
			return nil, d.Download(ctx, full, dst)
		})
	})
}

func (a *app) startAndroidInstall(s *androidMirrorStream, files []string) {
	if len(files) == 0 || !a.canUseDeviceTools(s) || s.tools.busy != nil {
		return
	}
	t := &s.tools
	t.close()
	t.page = "install"
	epoch := s.writerEpoch.Load()
	jobID := t.serial + 1
	a.deviceJob(s, func(ctx context.Context, d androiddevice.Device) (func(), error) {
		err := d.InstallPackages(ctx, files, func(result androiddevice.InstallResult) {
			a.updateAndroid(s, func() {
				if t.page == "install" && s.writerEpoch.Load() == epoch && a.canUseDeviceTools(s) && t.serial == jobID {
					t.installed = append(t.installed, result)
				}
			})
		})
		return nil, err
	})
}

func (a *app) androidDeviceMenu(c *ui.Context, m *popMenu, s *androidMirrorStream) {
	l := L(c)
	enabled := a.canUseDeviceTools(s) && s.tools.busy == nil
	canWrite := s.request.canWrite() && !a.remoteHost()
	item := func(label string) bool { return m.Item(label).Disabled(!enabled).Chosen() }
	if item(l.AndroidToolsInstall()) {
		a.pickAndroidFiles(s, func() ([]string, error) {
			return openDialog(mygo.OpenDialogOptions{Parent: s.hostWindow(a), Title: l.AndroidToolsInstall(), Message: l.AndroidToolsInstallHint(), Multiple: true, Filters: []mygo.FileFilter{{Name: "APK, APKS, APKM, XAPK", Extensions: []string{"apk", "apks", "apkm", "xapk"}}}})
		}, func(files []string) {
			a.startAndroidInstall(s, files)
		})
	}
	if item(l.AndroidToolsApps()) {
		a.openDeviceTool(s, "apps")
	}
	if item(l.AndroidToolsFiles()) {
		a.openDeviceTool(s, "files")
	}
	if item(l.AndroidToolsProxy()) {
		a.openDeviceTool(s, "proxy")
	}
	if item(l.AndroidToolsHotspot()) {
		a.openAndroidHotspot(s)
	}
	m.Separator()
	m.Submenu(l.AndroidToolsClipboard(), func(menu *popMenu) {
		a.androidClipboardModes(menu, s, l, enabled)
		if menu.Item(l.AndroidToolsCopyToPhone()).Disabled(!enabled).Chosen() {
			text := mygo.Clipboard.ReadText()
			if text == "" {
				s.setStatus(l.AndroidToolsEmptyClipboard())
			} else if dev := s.deviceSession.Load(); dev != nil {
				s.clipSync.noteSentText(text)
				a.deviceJob(s, func(ctx context.Context, _ androiddevice.Device) (func(), error) {
					err := dev.SetClipboard(ctx, text)
					if err != nil {
						a.update(func() { s.clipSync.clearSentText(text) })
						return nil, err
					}
					return func() { s.setStatus(l.AndroidStatusText()) }, nil
				})
			}
		}
		if menu.Item(l.AndroidToolsCopyToMac()).Disabled(!enabled).Chosen() {
			if dev := s.deviceSession.Load(); dev != nil {
				a.deviceJob(s, func(ctx context.Context, _ androiddevice.Device) (func(), error) {
					text, err := dev.ReadClipboard(ctx)
					return func() {
						if e := mygo.Clipboard.Write(transfer.TextData(text)); e != nil {
							a.err = errtext.Text(e)
							return
						}
						s.clipSync.noteLocalWrite()
					}, err
				})
			}
		}
	}).Disabled(!enabled)
	a.androidTouchFeedbackMenu(m, s, l, enabled)
	a.androidQualityMenu(m, s, l)
	if m.Item(l.AndroidToolbarSaveAs()).Disabled(s.displayedFrame == nil).Chosen() {
		a.saveAndroidScreenshotAs(s, l)
	}
	if canWrite && !s.agent && a.windowOwner().win != nil {
		modeLabel := l.AndroidViewOnly()
		if !s.control {
			modeLabel = l.AndroidControlStart()
		}
		if m.Item(modeLabel).Chosen() {
			a.restartAndroidStream(s, s.deviceID, !s.control)
		}
	}
	m.Separator()
	if m.Item(l.AndroidToolsReboot()).Disabled(!enabled).Danger().Chosen() {
		epoch := s.writerEpoch.Load()
		a.confirm(l.AndroidToolsReboot(), l.AndroidToolsRestartBody(), l.AndroidToolsRestart(), func() {
			a.updateAndroid(s, func() {
				if epoch == s.writerEpoch.Load() {
					a.deviceJob(s, func(ctx context.Context, d androiddevice.Device) (func(), error) { return nil, d.Reboot(ctx) })
				}
			})
		})
		if s.detached() && a.windowOwner().win != nil {
			a.windowOwner().win.Show()
			a.windowOwner().win.Focus()
		}
	}
}

func (a *app) androidDeviceDialog(c *ui.Context, s *androidMirrorStream) {
	if s == nil {
		return
	}
	a.syncAndroidClipboard(c, s)
	t := &s.tools
	if t.page == "hotspot" {
		a.androidHotspotDialog(c, s)
		return
	}
	if t.page == "" {
		return
	}
	if !a.canUseDeviceTools(s) {
		t.close()
		return
	}
	l := L(c)
	open := true
	ui.Modal(c.Key("android-device-dialog"), &open, func() {
		ui.Column(c).Width(targetDirectoryWidth()).Gap(pageGap).Children(func() {
			switch t.page {
			case "install":
				titleText(c, l.AndroidToolsInstall(), fsTitle)
			case "apps":
				titleText(c, l.AndroidToolsApps(), fsTitle)
			case "files":
				titleText(c, l.AndroidToolsFiles(), fsTitle)
			case "proxy":
				titleText(c, l.AndroidToolsProxy(), fsTitle)
			case "touch":
				titleText(c, l.AndroidToolsTouches(), fsTitle)
			}
			disabled := t.busy != nil || !t.loaded
			switch t.page {
			case "install":
				a.androidInstallResults(c, t, l)
			case "proxy":
				a.androidProxyFields(c, s, l, disabled)
			case "touch":
				v := t.touches
				ui.Checkbox(c, &v, l.AndroidToolsTouchesOn()).Disabled(disabled)
				if v != t.touches {
					a.deviceJob(s, func(ctx context.Context, d androiddevice.Device) (func(), error) {
						err := d.SetTouches(ctx, v)
						return func() { t.touches = v }, err
					})
				}
			case "files":
				a.androidDeviceList(c, s, l)
			case "apps":
				a.androidAppsList(c, s, l)
			}
			if t.err != nil {
				ui.Text(c, errtext.Text(t.err)).FontSize(fsBody).TextColor(c.Theme().Danger).Wrap()
			}
			ui.Row(c).Gap(pageGap).AlignItems(ui.Center).Children(func() {
				if t.busy != nil {
					ui.Text(c, l.AndroidToolsTransferring()).FontSize(fsSmall).TextColor(c.Theme().TextMuted)
				}
				ui.Box(c).Grow(1)
				if t.err != nil && t.page != "install" && textButton(c, l.CommonRetry()).Clicked() {
					if t.page == "files" && t.dir != "" {
						a.browseDeviceDirectory(s, t.dir)
					} else {
						a.openDeviceTool(s, t.page)
					}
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

func (a *app) androidDeviceList(c *ui.Context, s *androidMirrorStream, l locales.Messages) {
	t := &s.tools
	fieldInput(c, &t.search, l.AndroidToolsSearchFiles())
	ui.Text(c, t.dir).FontSize(fsCode).Wrap()
	ui.Row(c).Gap(pageGap).Children(func() {
		if textButton(c, l.AndroidToolsUp()).Disabled(!t.loaded || t.dir == "/" || t.busy != nil).Clicked() {
			a.browseDeviceDirectory(s, path.Dir(t.dir))
		}
		if textButton(c, l.CommonRefresh()).Disabled(t.busy != nil || !t.loaded).Clicked() {
			a.browseDeviceDirectory(s, t.dir)
		}
		if textButton(c, l.AndroidToolsUpload()).Disabled(!t.loaded || t.busy != nil).Clicked() {
			dir := t.dir
			a.pickAndroidFiles(s, func() ([]string, error) {
				return openDialog(mygo.OpenDialogOptions{Parent: s.hostWindow(a), Title: l.AndroidToolsUpload()})
			}, func(files []string) {
				file := files[0]
				a.deviceJob(s, func(ctx context.Context, d androiddevice.Device) (func(), error) {
					err := d.Upload(ctx, file, dir)
					return func() { a.browseDeviceDirectory(s, dir) }, err
				})
			})
		}
	})
	rows := t.rows
	if t.search != "" {
		needle := strings.ToLower(t.search)
		rows = nil
		for _, x := range t.rows {
			if strings.Contains(strings.ToLower(x.Name), needle) {
				rows = append(rows, x)
			}
		}
	}
	if len(rows) == 0 && t.loaded {
		label := l.FilesEmptyFolder()
		if t.search != "" {
			label = l.AndroidToolsNoFiles()
		}
		ui.Text(c, label).FontSize(fsBody).TextColor(c.Theme().TextMuted)
		return
	}
	t.list.Key = func(i int) any { return rows[i].Name }
	ui.List(c.Key("android-files-or-apps"), &t.list, len(rows), func(i int) {
		x := rows[i]
		row := ui.Row(c.Key(x.Name)).Height(pinnedRowHeight()).Gap(pageGap).AlignItems(ui.Center).Role(ui.RoleButton).Label(x.Name).Disabled(t.busy != nil)
		selectedBg(c, row, false)
		row.Children(func() {
			if x.Directory {
				ui.Icon(c, iconFolder).FontSize(iconSize)
			}
			ui.Text(c, x.Name).FontSize(fsBody).MaxLines(1).Tooltip(x.Name).Grow(1)
			if !x.Directory {
				ui.Icon(c, iconArrowDown).FontSize(iconSize)
			}
		})
		if row.Clicked() {
			a.openDeviceFile(s, x, l)
		}
	}).Height(targetDirectoryHeight())
}

func (a *app) refreshDeviceApps(s *androidMirrorStream) {
	a.deviceJob(s, func(ctx context.Context, d androiddevice.Device) (func(), error) {
		apps, err := d.Apps(ctx)
		return func() { s.tools.apps = apps; s.tools.loaded = true }, err
	})
}

func (a *app) androidAppsList(c *ui.Context, s *androidMirrorStream, l locales.Messages) {
	t := &s.tools
	fieldInput(c, &t.search, l.AndroidToolsSearchApps())
	ui.Row(c).Gap(pageGap).AlignItems(ui.Center).Children(func() {
		ui.Checkbox(c, &t.showSystem, l.AndroidToolsSystemApps())
		ui.Box(c).Grow(1)
		if textButton(c, l.CommonRefresh()).Disabled(t.busy != nil).Clicked() {
			a.refreshDeviceApps(s)
		}
	})
	var rows []androiddevice.App
	search := strings.ToLower(t.search)
	for _, app := range t.apps {
		if (t.showSystem || !app.System) && (search == "" || strings.Contains(strings.ToLower(app.Label+" "+app.Activity), search)) {
			rows = append(rows, app)
		}
	}
	if len(rows) == 0 && t.loaded {
		ui.Text(c, l.AndroidToolsNoApps()).FontSize(fsBody).TextColor(c.Theme().TextMuted)
		return
	}
	t.list.Key = func(i int) any { return rows[i].Package }
	ui.List(c.Key("android-launcher-apps"), &t.list, len(rows), func(i int) {
		item := rows[i]
		row := ui.Row(c.Key(item.Package)).Height(pinnedRowHeight()).AlignItems(ui.Center).Gap(pageGap).Role(ui.RoleButton).Label(item.Label).Disabled(t.busy != nil)
		selectedBg(c, row, false)
		row.Children(func() {
			ui.Text(c, item.Label).FontSize(fsBody).MaxLines(1).Grow(1)
			ui.Text(c, item.Package).FontSize(fsSmall).TextColor(c.Theme().TextMuted).MaxLines(1).Tooltip(item.Package)
		})
		if row.Clicked() {
			a.deviceJob(s, func(ctx context.Context, d androiddevice.Device) (func(), error) {
				return t.close, d.Launch(ctx, item.Activity)
			})
		}
	}).Height(targetDirectoryHeight())
}

func (a *app) refreshDeviceProxy(s *androidMirrorStream) {
	a.deviceJob(s, func(ctx context.Context, d androiddevice.Device) (func(), error) {
		p, err := d.Proxy(ctx)
		if err != nil {
			return nil, err
		}
		candidates, local, err := androiddevice.MacProxyCandidates(ctx)
		return func() {
			t := &s.tools
			t.proxySnapshot, t.proxy = p, p.Proxy
			t.proxyOn = p.Enabled()
			t.proxyCandidates = candidates
			t.localProxy = local
			t.loaded = true
			if err != nil {
				t.err = err
			}
		}, nil
	})
}

func (a *app) androidProxyFields(c *ui.Context, s *androidMirrorStream, l locales.Messages, disabled bool) {
	t := &s.tools
	status := l.AndroidProxyReading()
	if t.loaded {
		status = l.AndroidToolsProxyOff()
	}
	if t.proxyOn {
		status = l.AndroidToolsProxyOn()
	}
	ui.Row(c).AlignItems(ui.Center).Gap(pageGap).Children(func() {
		ui.Text(c, status).FontSize(fsBody).Grow(1)
		if textButton(c, l.AndroidToolsProxyDetect()).Disabled(t.busy != nil).Clicked() {
			a.refreshDeviceProxy(s)
		}
	})
	if t.loaded && t.proxySnapshot.SSID != "" {
		ui.Text(c, t.proxySnapshot.SSID).FontSize(fsSmall)
	}
	if textButton(c, l.AndroidProxyPhoneSettings()).Disabled(t.busy != nil).Clicked() {
		a.deviceJob(s, func(ctx context.Context, d androiddevice.Device) (func(), error) { return t.close, d.WiFiSettings(ctx) })
	}
	edit := func(value *string, label string) {
		ui.Column(c).Children(func() {
			ui.Text(c, label).FontSize(fsSmall)
			fieldInput(c, value, label).Label(label).Disabled(disabled)
		})
	}
	edit(&t.proxy.Host, l.AndroidToolsProxyHost())
	edit(&t.proxy.Port, l.AndroidToolsProxyPort())
	edit(&t.proxy.Bypass, l.AndroidToolsProxyBypass())

	if len(t.proxyCandidates) > 0 {
		ui.Text(c, l.AndroidToolsProxyMac()).FontSize(fsSmall).TextColor(c.Theme().TextMuted)
		for _, p := range t.proxyCandidates {
			if textButton(c, p.Host+":"+p.Port).Disabled(disabled).Clicked() {
				t.proxy.Host, t.proxy.Port = p.Host, p.Port
			}
		}
	} else if t.loaded && !t.localProxy {
		ui.Text(c, l.AndroidToolsProxyNoMac()).FontSize(fsSmall).TextColor(c.Theme().TextMuted)
	}
	if t.localProxy {
		ui.Text(c, l.AndroidToolsProxyMacLoopback()).FontSize(fsSmall).TextColor(c.Theme().TextMuted).Wrap()
	}
	apply := func(p androiddevice.Proxy) {
		before, sequence, epoch := t.proxySnapshot, t.serial, s.writerEpoch.Load()
		run := func() {
			if t.serial != sequence || s.writerEpoch.Load() != epoch || !a.canUseDeviceTools(s) {
				return
			}
			a.deviceJob(s, func(ctx context.Context, d androiddevice.Device) (func(), error) {
				err := d.SetProxy(ctx, before, p)
				return func() { a.refreshDeviceProxy(s) }, err
			})
		}
		if before.Enabled() && before.Proxy != p {
			a.confirm(l.AndroidToolsProxy(), l.AndroidProxyReplace(), l.CommonSave(), func() { a.updateAndroid(s, run) })
			if s.detached() && a.windowOwner().win != nil {
				a.windowOwner().win.Show()
				a.windowOwner().win.Focus()
			}
		} else {
			run()
		}
	}
	ui.Row(c).Gap(pageGap).Children(func() {
		if textButton(c, l.AndroidToolsProxyClear()).Disabled(disabled || !t.proxyOn).Clicked() {
			apply(androiddevice.Proxy{})
		}
		if accentButton(c, l.AndroidToolsProxyEnable()).Disabled(disabled || t.proxy.Host == "" || t.proxy.Port == "").Clicked() {
			p := t.proxy
			p.PAC = false
			apply(p)
		}
	})
}

func (a *app) androidInstallResults(c *ui.Context, t *androidDeviceTools, l locales.Messages) {
	if len(t.installed) == 0 {
		return
	}
	ui.Scroll(c.Key("android-install-receipts")).MaxHeight(targetDirectoryHeight()).Children(func() {
		ui.Column(c).Gap(pageGap).Children(func() {
			for _, result := range t.installed {
				label := result.Package
				if label == "" {
					label = strings.Join(result.Files, ", ")
				}
				ui.Column(c.Key(label)).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(pageGap).Children(func() {
						ui.Text(c, label).FontSize(fsBody).Grow(1).Wrap()
						if result.Err == nil {
							ui.Text(c, l.AndroidToolsInstalled()).FontSize(fsSmall)
						} else {
							ui.Text(c, l.AndroidToolsInstallFailed()).FontSize(fsSmall).TextColor(c.Theme().Danger)
						}
					})
					if result.Package != "" {
						ui.Text(c, strings.Join(result.Files, ", ")).FontSize(fsSmall).TextColor(c.Theme().TextMuted).Wrap()
					}
					if result.DataErr != nil {
						ui.Text(c, l.AndroidToolsDataFailed()).FontSize(fsSmall).TextColor(c.Theme().Danger).Wrap()
						ui.Text(c, errtext.Text(result.DataErr)).FontSize(fsSmall).TextColor(c.Theme().Danger).Wrap()
					}
					if result.Err != nil {
						ui.Text(c, errtext.Text(result.Err)).FontSize(fsSmall).TextColor(c.Theme().Danger).Wrap()
					}
				})
			}
		})
	})
}
