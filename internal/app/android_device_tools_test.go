package app

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"
	"posse/internal/androiddevice"
)

func TestAndroidDeviceMenuIdentityAndOrder(t *testing.T) {
	a, s := androidAgentFixture()
	s.agent, s.deviceID = false, "selected-usb"
	var labels []string
	tt := newTester(func(c *ui.Context) {
		m := newPopMenu(new(int), -1)
		l := L(c)
		a.androidDeviceMenu(c, m, s)
		want := []string{
			l.AndroidToolsInstall(), l.AndroidToolsApps(), l.AndroidToolsFiles(), l.AndroidToolsProxy(), l.AndroidToolsHotspot(),
			"",
			l.AndroidToolsClipboard(), l.AndroidToolsTouches(), l.AndroidQualitySettings(), l.AndroidToolbarSaveAs(),
			"",
			l.AndroidToolsReboot(),
		}
		labels = nil
		clipIdx, rebootIdx := -1, -1
		for i, item := range m.items {
			labels = append(labels, item.label)
			if item.label == l.AndroidToolsClipboard() {
				clipIdx = i
			}
			if item.label == l.AndroidToolsReboot() {
				rebootIdx = i
			}
			if item.label != "" && item.label != l.AndroidToolsTouches() && item.label != l.AndroidQualitySettings() && item.label != l.AndroidToolbarSaveAs() && item.disabled == a.canUseDeviceTools(s) {
				t.Fatal("wrong device tool access", item.label)
			}
		}
		if !slices.Equal(labels, want) {
			t.Fatal("wrong device menu order", labels)
		}
		if rebootIdx < 0 || !m.items[rebootIdx].danger || clipIdx < 0 || m.items[clipIdx].sub == nil || len(m.items[clipIdx].sub.items) != 7 {
			t.Fatal("restart or clipboard menu malformed")
		}
	}, 640, 480)
	tt.Frame()
	if !a.canUseDeviceTools(s) {
		t.Fatal("active mirror owner rejected")
	}
	ctx, cancel := context.WithCancel(t.Context())
	s.tools.busy = cancel
	s.tools.page = "files"
	s.setAgent(true)
	if ctx.Err() == nil || s.tools.busy != nil || s.tools.page != "" || a.canUseDeviceTools(s) {
		t.Fatal("grant to agent did not revoke device tasks")
	}
	tt.Frame()
	s.setAgent(false)
	a.viewGeneration.Add(1)
	tt.Frame()
	if a.canUseDeviceTools(s) {
		t.Fatal("stale owner can operate an Android device")
	}
}
func TestAndroidDeviceDialogsUseLoadedState(t *testing.T) {
	for _, page := range []string{"apps", "files", "proxy", "touch"} {
		t.Run(page, func(t *testing.T) {
			a, s := androidAgentFixture()
			s.agent, s.deviceID = false, "selected-usb"
			s.tools = androidDeviceTools{page: page, loaded: true, dir: "/sdcard", rows: []androiddevice.Entry{{Name: "fixture.txt"}}, apps: []androiddevice.App{{Label: "Test app", Package: "test.app", Activity: "test.app/.Main"}}, proxy: androiddevice.Proxy{Host: "proxy.example", Port: "3128"}}
			var expected string
			tt := newTester(func(c *ui.Context) {
				l := L(c)
				switch page {
				case "apps":
					expected = "Test app"
				case "files":
					expected = "fixture.txt"
				case "proxy":
					expected = l.AndroidToolsProxyDetect()
				case "touch":
					expected = l.AndroidToolsTouchesOn()
				}
				a.androidDeviceDialog(c, s)
			}, 900, 700)
			tt.Frame()
			tt.Frame()
			if !tt.HasText(expected) {
				if _, ok := tt.Find(expected); !ok {
					t.Fatal("missing visible device tool control", expected)
				}
			}
			s.setAgent(true)
			tt.Frame()
			if s.tools.page != "" {
				t.Fatal("read-only mirror retained device tools")
			}
		})
	}
}

func TestAndroidClipboardModesStopWithControl(t *testing.T) {
	for _, m := range []struct {
		value         androidClipMode
		send, receive bool
	}{{clipOff, false, false}, {clipBoth, true, true}, {clipToMac, false, true}, {clipToAndroid, true, false}} {
		if m.value.sends() != m.send || m.value.receives() != m.receive {
			t.Fatalf("wrong clipboard directions for %d", m.value)
		}
	}
	_, s := androidAgentFixture()
	s.agent = false
	ctx, cancel := context.WithCancel(t.Context())
	s.clipSync = androidClipboardSync{mode: clipBoth, ctx: ctx, cancel: cancel, serial: 123, revision: 456, sending: true, echo: [32]byte{1}}
	s.setAgent(true)
	if ctx.Err() == nil || s.clipSync.mode != clipOff || s.clipSync.serial != 124 || s.clipSync.sending || s.clipSync.echo != [32]byte{} {
		t.Fatal("agent takeover retained clipboard synchronization state")
	}
}

func TestAndroidInstallReceiptsDistinguishAppAndData(t *testing.T) {
	a, s := androidAgentFixture()
	s.agent, s.deviceID = false, "selected-usb"
	s.tools = androidDeviceTools{page: "install", installed: []androiddevice.InstallResult{
		{Package: "com.example.one", Files: []string{"base.apk", "config.zh.apk"}},
		{Package: "com.example.two", Files: []string{"two.apk"}, Err: errors.New("package manager refused")},
		{Package: "com.example.three", Files: []string{"main.apk"}, DataErr: errors.New("no space for expansion")},
	}}
	var labels []string
	tt := newTester(func(c *ui.Context) {
		l := L(c)
		labels = []string{l.AndroidToolsInstalled(), l.AndroidToolsInstallFailed(), l.AndroidToolsDataFailed(), "base.apk, config.zh.apk", "package manager refused", "no space for expansion"}
		a.androidDeviceDialog(c, s)
	}, 960, 850)
	tt.Frame()
	tt.Frame()
	for _, label := range labels {
		if !tt.HasText(label) {
			t.Fatal("missing receipt", label)
		}
	}
}

func TestAndroidManualClipboardUpdatesSyncGuard(t *testing.T) {
	a, _ := androidAgentFixture()
	cs := androidClipboardSync{mode: clipBoth}
	cs.noteSentText("hello")
	if cs.echo == [32]byte{} {
		t.Fatal("noteSentText did not record echo hash")
	}
	// 收到自己刚手动发送的文本应直接吞掉，不触发重复写回。
	a.acceptAndroidClipboard(&cs, "hello")
	if cs.echo != [32]byte{} {
		t.Fatal("matching echo hash was not consumed")
	}
	cs.noteSentText("retry")
	cs.clearSentText("retry")
	if cs.echo != [32]byte{} {
		t.Fatal("clearSentText did not reset echo hash")
	}
}
