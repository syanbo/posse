package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"posse/internal/androiddevice"
	"posse/internal/androidmirror"
	"posse/internal/rpc"
)

const testHierarchyXML = `<?xml version="1.0" encoding="UTF-8"?>
<hierarchy rotation="0" active-package="com.demo.app">
  <node class="android.widget.EditText" package="com.demo.app" resource-id="com.demo.app:id/input" text="" content-desc="Search" clickable="true" focusable="true" enabled="true" visible-to-user="true" bounds="[100,200][900,400]"/>
  <node class="android.widget.Button" package="com.demo.app" resource-id="com.demo.app:id/ok" text="Confirm" clickable="true" enabled="true" visible-to-user="true" bounds="[200,800][800,1000]"/>
</hierarchy>`

func androidAgentFixture() (*app, *androidMirrorStream) {
	var mainMu sync.Mutex
	a := &app{
		mainUpdate: func(fn func()) {
			mainMu.Lock()
			defer mainMu.Unlock()
			fn()
		},
		selected:   "w1",
		workspaces: []workspace{{ID: "w1", Terminals: []terminalInfo{{ID: "t1", Running: true, Agent: "claude"}}}},
		androidCaptureHierarchy: func(context.Context, *androidMirrorStream, string) (androiddevice.HierarchyCapture, error) {
			return androiddevice.HierarchyCapture{
				XML:    []byte(testHierarchyXML),
				Width:  1000,
				Height: 2000,
				Source: "uiautomation",
			}, nil
		},
	}
	s := &androidMirrorStream{
		deviceID:       "dev1",
		deviceName:     "Pixel 9",
		boundWorkspace: "w1",
		boundTerminal:  "t1",
		control:        true,
		ready:          true,
		agent:          true,
		drawn:          true,
		request:        a.request(),
		inputs:         newAndroidInputs(),
		shown:          4,
		displayedFrame: &androidPicture{image: image.NewRGBA(image.Rect(0, 0, 500, 1000)), generation: 4},
	}
	s.generation.Store(4)
	s.writerEpoch.Store(3)
	a.androidMirror = s
	a.androidDev.devices = []androidmirror.Device{{ID: "dev1", Name: "Pixel 9", State: "device"}}
	return a, s
}

func TestAndroidCtlReadOnlyWithoutGrant(t *testing.T) {
	a, s := androidAgentFixture()
	s.agent = false // 未授权写操作时，只读命令仍应免确认可用。

	h, ok := a.ctlServer().Handler("android.ctl")
	if !ok {
		t.Fatal("missing android.ctl handler")
	}

	// 1. status
	stRes, err := h(t.Context(), json.RawMessage(`{"terminal":"t1","action":"status"}`))
	if err != nil {
		t.Fatalf("status failed: %v", err)
	}
	b, _ := json.Marshal(stRes)
	if !strings.Contains(string(b), `"boundDevice":"dev1"`) {
		t.Fatalf("unexpected status response: %s", string(b))
	}

	// 2. observe
	obsRes, err := h(t.Context(), json.RawMessage(`{"terminal":"t1","action":"observe"}`))
	if err != nil {
		t.Fatalf("observe failed: %v", err)
	}
	var obsOut struct {
		Text string `json:"text"`
	}
	b, _ = json.Marshal(obsRes)
	_ = json.Unmarshal(b, &obsOut)
	if !strings.Contains(obsOut.Text, `[e2] Button text="Confirm"`) {
		t.Fatalf("unexpected observe output: %s", obsOut.Text)
	}

	// 3. screenshot --annotate（经 RPC 返回 JPEG 字节，由 CLI 负责落盘）
	shotRes, err := h(t.Context(), json.RawMessage(`{"terminal":"t1","action":"screenshot","annotate":true}`))
	if err != nil {
		t.Fatalf("screenshot failed: %v", err)
	}
	b, _ = json.Marshal(shotRes)
	var shotOut struct {
		Data      []byte `json:"data"`
		Annotated bool   `json:"annotated"`
	}
	if err := json.Unmarshal(b, &shotOut); err != nil {
		t.Fatalf("unmarshal screenshot response: %v", err)
	}
	if !shotOut.Annotated || len(shotOut.Data) == 0 {
		t.Fatalf("expected annotated jpeg bytes: %s", string(b))
	}
	img, err := jpeg.Decode(bytes.NewReader(shotOut.Data))
	if err != nil || img.Bounds().Size() != image.Pt(500, 1000) {
		t.Fatalf("unexpected jpeg image: %v err=%v", img, err)
	}

	// 4. wait --present
	waitRes, err := h(t.Context(), json.RawMessage(`{"terminal":"t1","action":"wait","present":[{"text":"Confirm"}],"timeoutMs":1000}`))
	if err != nil {
		t.Fatalf("wait failed: %v", err)
	}
	b, _ = json.Marshal(waitRes)
	if !strings.Contains(string(b), `"ok":true`) {
		t.Fatalf("unexpected wait response: %s", string(b))
	}
}

func nextAgentInput(t *testing.T, s *androidMirrorStream) androidInput {
	t.Helper()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for {
		if e, ok := s.inputs.pop(); ok {
			return e
		}
		select {
		case <-s.inputs.wake:
		case <-timer.C:
			t.Fatal("timed out waiting for Android input")
		}
	}
}

func TestAndroidCtlTapRefMapsPhysicalToVideoAndBackgroundContinues(t *testing.T) {
	a, s := androidAgentFixture()
	// 切到别的工作区且隐藏主窗后，已授权会话仍应允许继续操作。
	a.selected = "w2"
	s.drawn = false

	if _, err := a.androidCtl(t.Context(), json.RawMessage(`{"workspace":"w1","terminal":"t1","action":"observe"}`)); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	var resp any
	go func() {
		var err error
		resp, err = a.androidCtl(t.Context(), json.RawMessage(`{"workspace":"w1","terminal":"t1","action":"tap","ref":"e2","observe":false}`))
		done <- err
	}()

	// e2 物理中心是 (500, 900)，物理 1000x2000 → 视频 500x1000 应精确映射到 (250, 450)。
	down := nextAgentInput(t, s)
	if down.touch != androidmirror.Down || down.point != image.Pt(250, 450) || down.size != image.Pt(500, 1000) {
		t.Fatalf("unexpected scaled down input: %+v", down)
	}
	down.finish(nil)
	up := nextAgentInput(t, s)
	if up.touch != androidmirror.Up || up.point != image.Pt(250, 450) {
		t.Fatalf("unexpected up input: %+v", up)
	}
	up.finish(nil)

	if err := <-done; err != nil {
		t.Fatalf("tap e2 failed: %v", err)
	}
	b, _ := json.Marshal(resp)
	if !strings.Contains(string(b), `"x":500,"y":900`) {
		t.Fatalf("expected physical coordinates in receipt, got %s", string(b))
	}
}

func waitAuthPrompt(a *app) bool {
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		var has bool
		a.mainUpdate(func() { has = a.androidAuth != nil })
		if has {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

func TestAndroidCtlOnDemandAuthPrompt(t *testing.T) {
	// 1. 拒绝
	a, s := androidAgentFixture()
	s.agent = false
	done := make(chan error, 1)
	go func() {
		_, err := a.androidCtl(t.Context(), json.RawMessage(`{"workspace":"w1","terminal":"t1","action":"key","key":"back","observe":false}`))
		done <- err
	}()
	if !waitAuthPrompt(a) {
		t.Fatal("expected on-demand auth prompt")
	}
	a.mainUpdate(func() { a.resolveAndroidAuth(androidAuthDeny) })
	var re *rpc.Error
	if err := <-done; err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("expected denied error, got %v (%v)", err, re)
	}

	// 2. 允许本次：执行完后自动收回 agent 控制权
	a, s = androidAgentFixture()
	s.agent = false
	done = make(chan error, 1)
	go func() {
		_, err := a.androidCtl(t.Context(), json.RawMessage(`{"workspace":"w1","terminal":"t1","action":"key","key":"back","observe":false}`))
		done <- err
	}()
	if !waitAuthPrompt(a) {
		t.Fatal("expected on-demand auth prompt for allow-once")
	}
	a.mainUpdate(func() { a.resolveAndroidAuth(androidAuthAllowOnce) })
	keyEv := nextAgentInput(t, s)
	if keyEv.kind == androidReset {
		keyEv = nextAgentInput(t, s)
	}
	if keyEv.kind != androidKey || keyEv.key != 4 {
		t.Fatalf("unexpected key input: %+v", keyEv)
	}
	keyEv.finish(nil)
	if err := <-done; err != nil {
		t.Fatalf("allow-once action failed: %v", err)
	}
	var stillAgent bool
	a.mainUpdate(func() { stillAgent = s.agent })
	if stillAgent {
		t.Fatal("allow-once should release agent control after completion")
	}
}

func TestAndroidCtlBatchWithWait(t *testing.T) {
	a, s := androidAgentFixture()
	var calls atomic.Int32
	a.androidCaptureHierarchy = func(context.Context, *androidMirrorStream, string) (androiddevice.HierarchyCapture, error) {
		n := calls.Add(1)
		xml := testHierarchyXML
		if n >= 2 {
			xml = `<hierarchy active-package="com.demo.app"><node class="android.widget.TextView" package="com.demo.app" text="Done" visible-to-user="true" bounds="[0,0][200,100]"/></hierarchy>`
		}
		return androiddevice.HierarchyCapture{XML: []byte(xml), Width: 1000, Height: 2000, Source: "uiautomation"}, nil
	}

	done := make(chan error, 1)
	var resp any
	go func() {
		var err error
		resp, err = a.androidCtl(t.Context(), json.RawMessage(`{
			"workspace":"w1","terminal":"t1","action":"batch",
			"steps":[
				{"action":"key","key":"enter"},
				{"action":"wait","present":[{"text":"Done"}],"timeoutMs":1500,"pollMs":50}
			]
		}`))
		done <- err
	}()

	keyEv := nextAgentInput(t, s)
	keyEv.finish(nil)

	if err := <-done; err != nil {
		t.Fatalf("batch failed: %v", err)
	}
	var batchOut struct {
		Completed int    `json:"completed"`
		Text      string `json:"text"`
	}
	b, _ := json.Marshal(resp)
	_ = json.Unmarshal(b, &batchOut)
	if batchOut.Completed != 2 || !strings.Contains(batchOut.Text, `text="Done"`) {
		t.Fatalf("unexpected batch response: %s", string(b))
	}
}

func TestAndroidCtlHeadlessObserveAdoptedOnApproval(t *testing.T) {
	a, s := androidAgentFixture()
	// 尚未打开投屏时先只读 observe，应写入设备级无头快照。
	a.androidMirror = nil
	if _, err := a.androidCtl(t.Context(), json.RawMessage(`{"workspace":"w1","terminal":"t1","device":"dev1","action":"observe"}`)); err != nil {
		t.Fatalf("headless observe failed: %v", err)
	}

	// 随后投屏就绪并授权，不重跑 observe 直接 tap e2 应承接无头快照完成坐标映射。
	a.androidMirror = s
	done := make(chan error, 1)
	go func() {
		_, err := a.androidCtl(t.Context(), json.RawMessage(`{"workspace":"w1","terminal":"t1","device":"dev1","action":"tap","ref":"e2","observe":false}`))
		done <- err
	}()
	down := nextAgentInput(t, s)
	if down.touch != androidmirror.Down || down.point != image.Pt(250, 450) {
		t.Fatalf("expected adopted headless ref to map to (250,450), got %+v", down)
	}
	down.finish(nil)
	up := nextAgentInput(t, s)
	up.finish(nil)
	if err := <-done; err != nil {
		t.Fatalf("tap after headless observe failed: %v", err)
	}
}

func TestAndroidCtlBatchFailurePreservesStepAndData(t *testing.T) {
	a, s := androidAgentFixture()
	done := make(chan error, 1)
	go func() {
		_, err := a.androidCtl(t.Context(), json.RawMessage(`{
			"workspace":"w1","terminal":"t1","action":"batch",
			"steps":[
				{"action":"key","key":"enter"},
				{"action":"wait","present":[{"text":"NeverAppears"}],"timeoutMs":150,"pollMs":50}
			]
		}`))
		done <- err
	}()
	keyEv := nextAgentInput(t, s)
	keyEv.finish(nil)

	err := <-done
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("expected *rpc.Error, got %v", err)
	}
	if re.Code != rpc.CodeTimeout || !strings.Contains(re.Message, "step 2") {
		t.Fatalf("expected timeout error mentioning step 2, got code=%s msg=%q", re.Code, re.Message)
	}
	b, _ := json.Marshal(re.Data)
	var data struct {
		Completed int    `json:"completed"`
		Text      string `json:"text"`
	}
	if err := json.Unmarshal(b, &data); err != nil {
		t.Fatalf("unmarshal error data: %v", err)
	}
	if data.Completed != 1 || !strings.Contains(data.Text, `text="Confirm"`) {
		t.Fatalf("expected completed=1 and last observation in error data, got %s", string(b))
	}
}

func TestAndroidCtlTouchCancelCarriesEpochAndGeneration(t *testing.T) {
	a, s := androidAgentFixture()
	pt := image.Pt(1000, 2000)
	s.physSize.Store(&pt)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := a.androidCtl(ctx, json.RawMessage(`{"workspace":"w1","terminal":"t1","action":"tap","x":500,"y":900,"long":true,"durationMs":600,"observe":false}`))
		done <- err
	}()
	down := nextAgentInput(t, s)
	if down.touch != androidmirror.Down {
		t.Fatalf("expected Down event, got %+v", down)
	}
	down.finish(nil)
	// 在长按期间取消 ctx，收尾 Cancel 必须携带同样的 agentEpoch 和 generation。
	cancel()
	cancelEv := nextAgentInput(t, s)
	if cancelEv.touch != androidmirror.Cancel {
		t.Fatalf("expected Cancel event, got %+v", cancelEv)
	}
	if cancelEv.agentEpoch != down.agentEpoch || cancelEv.generation != down.generation {
		t.Fatalf("cancel event lost epoch/generation: down=(%d,%d) cancel=(%d,%d)",
			down.agentEpoch, down.generation, cancelEv.agentEpoch, cancelEv.generation)
	}
	cancelEv.finish(nil)
	if err := <-done; err == nil {
		t.Fatal("expected canceled error from long tap")
	}
}
