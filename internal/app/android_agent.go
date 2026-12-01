package app

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"strings"
	"time"
	"unicode/utf8"

	"posse/internal/androidassets"
	"posse/internal/androiddevice"
	"posse/internal/androidmirror"
	"posse/internal/androidui"
	"posse/internal/rpc"
)

type androidCtlRequest struct {
	Workspace  string                `json:"workspace,omitempty"`
	Terminal   string                `json:"terminal,omitempty"`
	Device     string                `json:"device,omitempty"`
	Action     string                `json:"action"`
	Ref        string                `json:"ref,omitempty"`
	X          *int                  `json:"x,omitempty"`
	Y          *int                  `json:"y,omitempty"`
	EndX       *int                  `json:"endX,omitempty"`
	EndY       *int                  `json:"endY,omitempty"`
	Direction  string                `json:"direction,omitempty"`
	DurationMs *int                  `json:"durationMs,omitempty"`
	Long       bool                  `json:"long,omitempty"`
	Double     bool                  `json:"double,omitempty"`
	Key        string                `json:"key,omitempty"`
	Text       string                `json:"text,omitempty"`
	Clear      bool                  `json:"clear,omitempty"`
	Enter      bool                  `json:"enter,omitempty"`
	Query      string                `json:"query,omitempty"`
	HasQuery   bool                  `json:"hasQuery,omitempty"`
	Limit      int                   `json:"limit,omitempty"`
	Observe    *bool                 `json:"observe,omitempty"`
	Annotate   bool                  `json:"annotate,omitempty"`
	Present    []androidui.Condition `json:"present,omitempty"`
	Absent     []androidui.Condition `json:"absent,omitempty"`
	TimeoutMs  int                   `json:"timeoutMs,omitempty"`
	PollMs     int                   `json:"pollMs,omitempty"`
	Steps      []androidBatchStep    `json:"steps,omitempty"`
}

type androidBatchStep struct {
	Action     string                `json:"action"`
	Ref        string                `json:"ref,omitempty"`
	X          *int                  `json:"x,omitempty"`
	Y          *int                  `json:"y,omitempty"`
	EndX       *int                  `json:"endX,omitempty"`
	EndY       *int                  `json:"endY,omitempty"`
	Direction  string                `json:"direction,omitempty"`
	DurationMs *int                  `json:"durationMs,omitempty"`
	Long       bool                  `json:"long,omitempty"`
	Double     bool                  `json:"double,omitempty"`
	Key        string                `json:"key,omitempty"`
	Text       string                `json:"text,omitempty"`
	Clear      bool                  `json:"clear,omitempty"`
	Enter      bool                  `json:"enter,omitempty"`
	Present    []androidui.Condition `json:"present,omitempty"`
	Absent     []androidui.Condition `json:"absent,omitempty"`
	TimeoutMs  int                   `json:"timeoutMs,omitempty"`
	PollMs     int                   `json:"pollMs,omitempty"`
}

type androidAgentGrant struct {
	stream     *androidMirrorStream
	epoch      uint64
	generation uint64
}

type androidObservePayload struct {
	Text              string           `json:"text"`
	SnapshotID        string           `json:"snapshotId"`
	Generation        uint64           `json:"generation"`
	Width             int              `json:"width"`
	Height            int              `json:"height"`
	ForegroundPackage string           `json:"foregroundPackage,omitempty"`
	Source            string           `json:"source"`
	Protected         bool             `json:"protected"`
	Candidates        int              `json:"candidates"`
	Matched           int              `json:"matched"`
	Shown             int              `json:"shown"`
	Truncated         bool             `json:"truncated"`
	Nodes             []androidui.Node `json:"nodes"`
}

var androidAgentKeys = map[string]int{
	"back": 4, "home": 3, "recent": 187, "enter": 66,
	"dpadUp": 19, "dpadDown": 20, "dpadLeft": 21, "dpadRight": 22,
	"wake": 224, "del": 67, "tab": 61, "escape": 111,
}

func (p *androidCtlRequest) wantObserve() bool {
	return p.Observe == nil || *p.Observe
}

func (a *app) headlessSnapStore(deviceID string) *androidui.SnapshotStore {
	owner := a.windowOwner()
	owner.androidHeadlessMu.Lock()
	defer owner.androidHeadlessMu.Unlock()
	if owner.androidHeadlessSnaps == nil {
		owner.androidHeadlessSnaps = map[string]*androidui.SnapshotStore{}
	}
	st := owner.androidHeadlessSnaps[deviceID]
	if st == nil {
		st = &androidui.SnapshotStore{}
		owner.androidHeadlessSnaps[deviceID] = st
	}
	return st
}

// adoptHeadlessSnapshot 将开流之前同设备最近一次无头 observe 的快照迁移到新建流，
// 让「未开投屏先 observe → 审批开流 → tap eN」一次成功而不触发二次弹窗。
func (a *app) adoptHeadlessSnapshot(s *androidMirrorStream, videoSize image.Point) {
	if s == nil || s.deviceID == "" {
		return
	}
	gen := s.generation.Load()
	if gen == 0 || s.uiSnapshots.Last(gen) != nil {
		return
	}
	st := a.headlessSnapStore(s.deviceID)
	obs := st.Last(0)
	if obs == nil || time.Since(obs.CapturedAt) > 2*time.Minute {
		return
	}
	// 仅在屏幕方向一致时迁移，避免旋转后的旧坐标误用。
	if obs.Width != obs.Height && videoSize.X != videoSize.Y && (obs.Width > obs.Height) != (videoSize.X > videoSize.Y) {
		return
	}
	s.uiSnapshots.Save(obs, gen)
	phys := image.Pt(obs.Width, obs.Height)
	s.physSize.Store(&phys)
}

func (a *app) androidCtl(ctx context.Context, raw json.RawMessage) (result any, err error) {
	if !utf8.Valid(raw) {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "Android request must use UTF-8")
	}
	var p androidCtlRequest
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	switch p.Action {
	case "status":
		return a.androidCtlStatus(ctx, p)
	case "observe":
		return a.androidCtlObserve(ctx, p)
	case "screenshot":
		return a.androidCtlScreenshot(ctx, p)
	case "wait":
		return a.androidCtlWait(ctx, p)
	case "tap", "swipe", "fill", "key", "batch":
		return a.androidCtlWrite(ctx, p)
	default:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unknown Android action %q", p.Action)
	}
}

type androidStatusDevice struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	State         string `json:"state"`
	BoundTerminal string `json:"boundTerminal,omitempty"`
	AgentAllowed  bool   `json:"agentAllowed,omitempty"`
	Open          bool   `json:"open,omitempty"`
}

func (a *app) androidCtlStatus(ctx context.Context, p androidCtlRequest) (any, error) {
	var resp struct {
		Devices     []androidStatusDevice `json:"devices"`
		BoundDevice string                `json:"boundDevice,omitempty"`
	}
	err := a.onMain(ctx, func() {
		owner := a.windowOwner()
		streams := owner.allAndroidStreams()
		byID := map[string]*androidMirrorStream{}
		for _, s := range streams {
			if s.deviceID != "" {
				byID[s.deviceID] = s
			}
			if p.Terminal != "" && s.boundTerminal == p.Terminal && resp.BoundDevice == "" && s.deviceID != "" {
				resp.BoundDevice = s.deviceID
			}
		}
		seen := map[string]bool{}
		for _, d := range owner.androidDev.devices {
			seen[d.ID] = true
			item := androidStatusDevice{
				ID:    d.ID,
				Name:  cmp.Or(d.Name, d.ID),
				State: d.State,
			}
			if s := byID[d.ID]; s != nil {
				item.Open = true
				item.BoundTerminal = s.boundTerminal
				item.AgentAllowed = s.agent
			}
			resp.Devices = append(resp.Devices, item)
		}
		for _, s := range streams {
			if s.deviceID != "" && !seen[s.deviceID] {
				resp.Devices = append(resp.Devices, androidStatusDevice{
					ID:            s.deviceID,
					Name:          cmp.Or(s.deviceName, s.deviceID),
					State:         "device",
					BoundTerminal: s.boundTerminal,
					AgentAllowed:  s.agent,
					Open:          true,
				})
			}
		}
	})
	return resp, err
}

// resolveAndroidTarget 为只读或写操作定位目标设备与已打开的投屏流。
func (a *app) resolveAndroidTarget(ctx context.Context, p androidCtlRequest) (stream *androidMirrorStream, deviceID string, err error) {
	var resolveErr error
	err = a.onMain(ctx, func() {
		owner := a.windowOwner()
		if p.Device != "" {
			deviceID = p.Device
			stream = owner.findAndroidStreamByDevice(p.Device)
			return
		}
		if p.Terminal != "" {
			if s := owner.findAndroidStreamByTerminal(p.Terminal); s != nil {
				stream = s
				deviceID = s.deviceID
				return
			}
		}
		if owner.androidMirror != nil && owner.androidMirror.deviceID != "" {
			stream = owner.androidMirror
			deviceID = owner.androidMirror.deviceID
			return
		}
		ready := readyAndroidDevices(owner.androidDev.devices)
		if len(ready) == 1 {
			deviceID = ready[0].ID
			stream = owner.findAndroidStreamByDevice(deviceID)
			return
		}
		if len(ready) > 1 {
			resolveErr = rpc.Errorf(rpc.CodeBadRequest, "multiple Android devices are connected; pass -s <serial>")
			return
		}
		resolveErr = rpc.Errorf(rpc.CodeNotFound, "no ready Android device detected")
	})
	if err != nil {
		return nil, "", err
	}
	return stream, deviceID, resolveErr
}

func (a *app) captureHierarchyFor(ctx context.Context, s *androidMirrorStream, deviceID string) (androiddevice.HierarchyCapture, bool, uint64, *androidui.SnapshotStore, error) {
	owner := a.windowOwner()
	var (
		protected bool
		gen       uint64
		store     *androidui.SnapshotStore
		daemon    *androiddevice.HierarchyDaemon
	)
	if s != nil {
		protected = s.screenMon.current() == screenProtected
		gen = s.generation.Load()
		store = &s.uiSnapshots
		daemon = s.uiDaemon.Load()
		if deviceID == "" {
			deviceID = s.deviceID
		}
	} else {
		store = a.headlessSnapStore(deviceID)
	}
	if owner.androidCaptureHierarchy != nil {
		cap, err := owner.androidCaptureHierarchy(ctx, s, deviceID)
		return cap, protected, gen, store, err
	}
	adb, server, err := androidassets.Paths()
	if err != nil {
		return androiddevice.HierarchyCapture{}, false, 0, store, err
	}
	dev := androiddevice.Device{
		Bridge: androidmirror.Client{ADBPath: adb, ServerPath: server},
		Serial: deviceID,
	}
	cap, err := dev.CaptureHierarchy(ctx, daemon)
	return cap, protected, gen, store, err
}

func (a *app) observeOnce(ctx context.Context, s *androidMirrorStream, deviceID string, filter androidui.FilterOptions) (androidObservePayload, *androidui.Observation, error) {
	cap, protected, gen, store, err := a.captureHierarchyFor(ctx, s, deviceID)
	if err != nil {
		return androidObservePayload{}, nil, err
	}
	obs, err := androidui.ParseXML(cap.XML, cap.Width, cap.Height, cap.Source, protected)
	if err != nil {
		return androidObservePayload{}, nil, err
	}
	store.Save(obs, gen)
	if s != nil {
		phys := image.Pt(obs.Width, obs.Height)
		s.physSize.Store(&phys)
	}
	filtered, err := androidui.Filter(obs, filter)
	if err != nil {
		return androidObservePayload{}, nil, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
	}
	text := androidui.FormatText(filtered)
	payload := androidObservePayload{
		Text:              text,
		SnapshotID:        obs.SnapshotID,
		Generation:        obs.Generation,
		Width:             obs.Width,
		Height:            obs.Height,
		ForegroundPackage: obs.ForegroundPackage,
		Source:            obs.Source,
		Protected:         obs.Protected,
		Candidates:        filtered.CandidateCount,
		Matched:           filtered.MatchedCount,
		Shown:             len(filtered.Nodes),
		Truncated:         filtered.Truncated,
		Nodes:             filtered.Nodes,
	}
	return payload, obs, nil
}

func (a *app) androidCtlObserve(ctx context.Context, p androidCtlRequest) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	s, deviceID, err := a.resolveAndroidTarget(ctx, p)
	if err != nil {
		return nil, err
	}
	payload, _, err := a.observeOnce(ctx, s, deviceID, androidui.FilterOptions{
		Query:    p.Query,
		HasQuery: p.HasQuery,
		Limit:    p.Limit,
	})
	if err != nil {
		return nil, err
	}
	return payload, nil
}

// androidCtlScreenshot 编码 JPEG 字节并随 RPC 返回，由 CLI 进程在调用方权限下自行落盘（对齐 web.screenshot）。
func (a *app) androidCtlScreenshot(ctx context.Context, p androidCtlRequest) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	s, deviceID, err := a.resolveAndroidTarget(ctx, p)
	if err != nil {
		return nil, err
	}
	var (
		frameImg     image.Image
		gen          uint64
		physW, physH int
	)
	if s != nil {
		_ = a.onMain(ctx, func() {
			s.takeLatestFrame()
			if s.displayedFrame != nil && s.displayedFrame.image != nil {
				frameImg = s.displayedFrame.image
				gen = s.displayedFrame.generation
			}
		})
	}
	if frameImg == nil {
		adb, server, err := androidassets.Paths()
		if err != nil {
			return nil, err
		}
		client := androidmirror.Client{ADBPath: adb, ServerPath: server}
		raw, err := client.DeviceRaw(ctx, deviceID, "exec-out", "screencap", "-p")
		if err != nil {
			return nil, fmt.Errorf("Android screencap failed: %w", err)
		}
		img, _, err := image.Decode(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("decode Android screenshot: %w", err)
		}
		frameImg = img
	}

	var annotated bool
	var snapshotID string
	if p.Annotate {
		// --annotate 始终实时采集与当前画面一致的 UI 树，避免同分辨率页面跳转后叠画旧页标注框。
		if _, fresh, oerr := a.observeOnce(ctx, s, deviceID, androidui.FilterOptions{}); oerr == nil && fresh != nil {
			frameImg = androidui.AnnotateFrame(frameImg, fresh)
			annotated = true
			snapshotID = fresh.SnapshotID
			physW, physH = fresh.Width, fresh.Height
		}
	} else if s != nil {
		if ps, ok := s.uiSnapshots.PhysicalSize(gen); ok {
			physW, physH = ps.X, ps.Y
		} else if ps := s.physSize.Load(); ps != nil {
			physW, physH = ps.X, ps.Y
		}
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, frameImg, &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	sz := frameImg.Bounds().Size()
	return struct {
		Data           []byte `json:"data"`
		MimeType       string `json:"mimeType"`
		Width          int    `json:"width"`
		Height         int    `json:"height"`
		PhysicalWidth  int    `json:"physicalWidth,omitempty"`
		PhysicalHeight int    `json:"physicalHeight,omitempty"`
		Generation     uint64 `json:"generation,omitempty"`
		SnapshotID     string `json:"snapshotId,omitempty"`
		Annotated      bool   `json:"annotated"`
	}{
		Data:           buf.Bytes(),
		MimeType:       "image/jpeg",
		Width:          sz.X,
		Height:         sz.Y,
		PhysicalWidth:  physW,
		PhysicalHeight: physH,
		Generation:     gen,
		SnapshotID:     snapshotID,
		Annotated:      annotated,
	}, nil
}

func (a *app) runWait(ctx context.Context, s *androidMirrorStream, deviceID string, present, absent []androidui.Condition, timeoutMs, pollMs int) (androidObservePayload, int, time.Duration, error) {
	if len(present) == 0 && len(absent) == 0 {
		return androidObservePayload{}, 0, 0, rpc.Errorf(rpc.CodeBadRequest, "wait requires --present or --absent conditions")
	}
	for _, c := range append(append([]androidui.Condition{}, present...), absent...) {
		if err := c.Validate(); err != nil {
			return androidObservePayload{}, 0, 0, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
		}
	}
	if timeoutMs <= 0 {
		timeoutMs = 10000
	}
	if timeoutMs < 100 || timeoutMs > 30000 {
		return androidObservePayload{}, 0, 0, rpc.Errorf(rpc.CodeBadRequest, "wait timeout must be between 100 and 30000 ms")
	}
	if pollMs <= 0 {
		pollMs = 250
	}
	if pollMs < 50 || pollMs > 1000 {
		return androidObservePayload{}, 0, 0, rpc.Errorf(rpc.CodeBadRequest, "wait poll interval must be between 50 and 1000 ms")
	}

	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()
	started := time.Now()
	attempts := 0
	var lastPayload androidObservePayload
	var lastErr error

	timeoutErr := func() error {
		if lastErr != nil {
			return rpc.Errorf(rpc.CodeTimeout, "Android wait timed out (%v)", lastErr)
		}
		return rpc.Errorf(rpc.CodeTimeout, "Android wait condition not met within %dms", timeoutMs)
	}

	for {
		attempts++
		payload, obs, err := a.observeOnce(waitCtx, s, deviceID, androidui.FilterOptions{})
		if err == nil {
			lastPayload = payload
			lastErr = nil
			presentOK := len(present) == 0 || androidui.CheckPresent(obs, present)
			absentOK := true
			if len(absent) > 0 {
				var readable bool
				absentOK, readable = androidui.CheckAbsent(obs, absent)
				if !readable {
					lastErr = errors.New("Android screen content is unreadable or protected")
				}
			}
			if presentOK && absentOK {
				return payload, attempts, time.Since(started), nil
			}
		} else {
			if ctx.Err() != nil {
				return lastPayload, attempts, time.Since(started), ctx.Err()
			}
			// 单次读取正好踩中 waitCtx 截止时不覆盖上一次有效失败原因。
			if !errors.Is(err, context.DeadlineExceeded) || lastErr == nil {
				lastErr = err
			}
		}
		if waitCtx.Err() != nil {
			return lastPayload, attempts, time.Since(started), timeoutErr()
		}
		timer := time.NewTimer(time.Duration(pollMs) * time.Millisecond)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			if ctx.Err() != nil {
				return lastPayload, attempts, time.Since(started), ctx.Err()
			}
			return lastPayload, attempts, time.Since(started), timeoutErr()
		case <-timer.C:
		}
	}
}

func (a *app) androidCtlWait(ctx context.Context, p androidCtlRequest) (any, error) {
	s, deviceID, err := a.resolveAndroidTarget(ctx, p)
	if err != nil {
		return nil, err
	}
	payload, attempts, elapsed, err := a.runWait(ctx, s, deviceID, p.Present, p.Absent, p.TimeoutMs, p.PollMs)
	if err != nil {
		return nil, err
	}
	return struct {
		OK          bool                  `json:"ok"`
		Attempts    int                   `json:"attempts"`
		ElapsedMs   int64                 `json:"elapsedMs"`
		Text        string                `json:"text"`
		Observation androidObservePayload `json:"observation"`
	}{
		OK:          true,
		Attempts:    attempts,
		ElapsedMs:   elapsed.Milliseconds(),
		Text:        payload.Text,
		Observation: payload,
	}, nil
}

func summarizeWriteRequest(p androidCtlRequest) string {
	switch p.Action {
	case "tap":
		if p.Ref != "" {
			return "tap " + p.Ref
		}
		if p.X != nil && p.Y != nil {
			return fmt.Sprintf("tap (%d, %d)", *p.X, *p.Y)
		}
		return "tap"
	case "swipe":
		if p.Direction != "" {
			return "swipe " + p.Direction
		}
		return "swipe"
	case "fill":
		if p.Ref != "" {
			return "fill " + p.Ref
		}
		return "fill"
	case "key":
		return "key " + p.Key
	case "batch":
		return fmt.Sprintf("batch (%d steps)", len(p.Steps))
	default:
		return p.Action
	}
}

func validateStepStatic(step androidBatchStep) error {
	switch step.Action {
	case "tap":
		if step.Long && step.Double {
			return rpc.Errorf(rpc.CodeBadRequest, "tap cannot use both --long and --double")
		}
		if step.Ref == "" && (step.X == nil || step.Y == nil) {
			return rpc.Errorf(rpc.CodeBadRequest, "provide an element ref (e.g. e1) or x and y coordinates")
		}
	case "swipe":
		if step.DurationMs != nil && (*step.DurationMs < 50 || *step.DurationMs > 3000) {
			return rpc.Errorf(rpc.CodeBadRequest, "Android swipe duration must be 50 to 3000 ms")
		}
		if step.Direction != "" {
			switch strings.ToLower(step.Direction) {
			case "up", "down", "left", "right":
			default:
				return rpc.Errorf(rpc.CodeBadRequest, "unknown swipe direction %q (use up, down, left, or right)", step.Direction)
			}
		} else if step.X == nil || step.Y == nil || step.EndX == nil || step.EndY == nil {
			return rpc.Errorf(rpc.CodeBadRequest, "swipe requires direction or x, y, endX, endY coordinates")
		}
	case "key":
		if _, ok := androidAgentKeys[step.Key]; !ok {
			return rpc.Errorf(rpc.CodeBadRequest, "unknown Android key %q", step.Key)
		}
	case "fill":
		if !step.Clear && step.Text == "" {
			return rpc.Errorf(rpc.CodeBadRequest, "provide up to 32768 bytes of nonempty UTF-8 text")
		}
		if len(step.Text) > 32768 || !utf8.ValidString(step.Text) {
			return rpc.Errorf(rpc.CodeBadRequest, "provide up to 32768 bytes of nonempty UTF-8 text")
		}
	case "wait":
		if len(step.Present) == 0 && len(step.Absent) == 0 {
			return rpc.Errorf(rpc.CodeBadRequest, "wait requires --present or --absent conditions")
		}
		for _, c := range append(append([]androidui.Condition{}, step.Present...), step.Absent...) {
			if err := c.Validate(); err != nil {
				return rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
			}
		}
		if step.TimeoutMs != 0 && (step.TimeoutMs < 100 || step.TimeoutMs > 30000) {
			return rpc.Errorf(rpc.CodeBadRequest, "wait timeout must be between 100 and 30000 ms")
		}
		if step.PollMs != 0 && (step.PollMs < 50 || step.PollMs > 1000) {
			return rpc.Errorf(rpc.CodeBadRequest, "wait poll interval must be between 50 and 1000 ms")
		}
	default:
		return rpc.Errorf(rpc.CodeBadRequest, "unknown Android step action %q", step.Action)
	}
	return nil
}

// acquireAndroidWriteGrant 确保目标流已开启且当前终端已获控制授权；未授权时弹轻审批条等待用户决策。
func (a *app) acquireAndroidWriteGrant(ctx context.Context, p androidCtlRequest) (grant androidAgentGrant, releaseOnce func(), err error) {
	if p.Workspace == "" || p.Terminal == "" {
		return androidAgentGrant{}, nil, rpc.Errorf(rpc.CodeBadRequest, "Android write actions require POSSE_WORKSPACE_ID and POSSE_TERMINAL_ID")
	}

	var (
		found    *androidMirrorStream
		deviceID string
		badTerm  bool
		noDevErr error
	)
	err = a.onMain(ctx, func() {
		owner := a.windowOwner()
		w, terminal := owner.findTerminal(p.Terminal)
		if terminal == nil || !terminal.Running || w.ID != p.Workspace {
			badTerm = true
			return
		}
		// 优先匹配已授权给本终端的活跃流（允许后台继续操作，不要求当前窗口或标签页聚焦）。
		for _, cand := range owner.allAndroidStreams() {
			if p.Device != "" && cand.deviceID != p.Device {
				continue
			}
			if cand.boundTerminal == p.Terminal && cand.boundWorkspace == p.Workspace &&
				cand.agent && cand.control && cand.streamCanWrite() && cand.ready && cand.err == nil {
				found = cand
				return
			}
		}
		if p.Device != "" {
			deviceID = p.Device
			return
		}
		if s := owner.findAndroidStreamByTerminal(p.Terminal); s != nil && s.deviceID != "" {
			deviceID = s.deviceID
			return
		}
		if owner.androidMirror != nil && owner.androidMirror.deviceID != "" {
			deviceID = owner.androidMirror.deviceID
			return
		}
		ready := readyAndroidDevices(owner.androidDev.devices)
		if len(ready) == 1 {
			deviceID = ready[0].ID
		} else if len(ready) > 1 {
			noDevErr = rpc.Errorf(rpc.CodeBadRequest, "multiple Android devices are connected; pass -s <serial>")
		} else {
			noDevErr = rpc.Errorf(rpc.CodeNotFound, "no ready Android device detected")
		}
	})
	if err != nil {
		return androidAgentGrant{}, nil, err
	}
	if badTerm {
		return androidAgentGrant{}, nil, rpc.Errorf(rpc.CodeReadOnly, "run posse android from a running Posse terminal in this workspace")
	}
	if noDevErr != nil {
		return androidAgentGrant{}, nil, noDevErr
	}

	newlyGranted := false
	if found == nil {
		authCtx, cancelAuth := context.WithTimeout(ctx, 30*time.Second)
		decision, aerr := a.requestAndroidControl(authCtx, p.Workspace, p.Terminal, deviceID, summarizeWriteRequest(p))
		cancelAuth()
		if aerr != nil {
			if errors.Is(aerr, context.DeadlineExceeded) {
				return androidAgentGrant{}, nil, rpc.Errorf(rpc.CodeTimeout, "timed out waiting for user approval to control Android device")
			}
			return androidAgentGrant{}, nil, aerr
		}
		if decision == androidAuthDeny {
			return androidAgentGrant{}, nil, rpc.Errorf(rpc.CodeReadOnly, "Android control request was denied by the user")
		}
		if err := a.onMain(ctx, func() {
			owner := a.windowOwner()
			owner.openAndroidDevice(deviceID, p.Workspace, p.Terminal)
			if s := owner.findAndroidStreamByDevice(deviceID); s != nil {
				// 若原流处于“仅观看”模式，升级为可操控流再授权给本会话。
				if !s.control && owner.win != nil {
					s = owner.restartAndroidStream(s, deviceID, true)
				}
				if s != nil {
					s.boundWorkspace = p.Workspace
					s.boundTerminal = p.Terminal
					if s.control {
						s.setAgent(true)
						newlyGranted = true
					}
				}
			}
		}); err != nil {
			return androidAgentGrant{}, nil, err
		}
		// 等待投屏连接就绪并收到首帧。
		readyDeadline := time.Now().Add(6 * time.Second)
		for {
			var readyStream *androidMirrorStream
			var streamErr error
			if err := a.onMain(ctx, func() {
				owner := a.windowOwner()
				s := owner.findAndroidStreamByDevice(deviceID)
				if s == nil {
					return
				}
				if s.err != nil {
					streamErr = s.err
					return
				}
				if !s.control {
					streamErr = rpc.Errorf(rpc.CodeReadOnly, "Android device is read-only")
					return
				}
				s.takeLatestFrame()
				if s.ready && s.displayedFrame != nil && s.displayedFrame.image != nil && s.generation.Load() != 0 {
					if s.boundTerminal == p.Terminal && s.agent {
						readyStream = s
					}
				}
			}); err != nil {
				return androidAgentGrant{}, nil, err
			}
			if streamErr != nil {
				return androidAgentGrant{}, nil, streamErr
			}
			if readyStream != nil {
				found = readyStream
				break
			}
			if time.Now().After(readyDeadline) {
				return androidAgentGrant{}, nil, rpc.Errorf(rpc.CodeTimeout, "Android screen did not become ready after approval")
			}
			select {
			case <-ctx.Done():
				return androidAgentGrant{}, nil, ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
		if decision == androidAuthAllowOnce {
			target := found
			releaseOnce = func() {
				cleanCtx, cancelClean := context.WithTimeout(a.windowOwner().windowContext(), time.Second)
				defer cancelClean()
				_ = a.onMain(cleanCtx, func() {
					if a.isAndroidStreamActive(target) && target.boundTerminal == p.Terminal {
						target.setAgent(false)
					}
				})
			}
		}
	}

	g, videoSize, err := a.checkAndroidWriteGrant(ctx, p.Workspace, p.Terminal, found, nil)
	if err != nil {
		if releaseOnce != nil {
			releaseOnce()
		} else if newlyGranted && found != nil {
			cleanCtx, cancelClean := context.WithTimeout(a.windowOwner().windowContext(), time.Second)
			_ = a.onMain(cleanCtx, func() {
				if a.isAndroidStreamActive(found) && found.boundTerminal == p.Terminal {
					found.setAgent(false)
				}
			})
			cancelClean()
		}
		return androidAgentGrant{}, nil, err
	}
	a.adoptHeadlessSnapshot(found, videoSize)
	return g, releaseOnce, nil
}

// checkAndroidWriteGrant 校验流控制权、代次与画面尺寸，不强制要求主窗口或当前分栏在前台聚焦。
func (a *app) checkAndroidWriteGrant(ctx context.Context, wsID, termID string, s *androidMirrorStream, prior *androidAgentGrant) (androidAgentGrant, image.Point, error) {
	var (
		denied    error
		g         androidAgentGrant
		videoSize image.Point
	)
	err := a.onMain(ctx, func() {
		owner := a.windowOwner()
		w, terminal := owner.findTerminal(termID)
		if s == nil || !owner.isAndroidStreamActive(s) || terminal == nil || !terminal.Running || w.ID != wsID ||
			s.boundTerminal != termID || s.boundWorkspace != wsID || !s.agent || !s.control || !s.streamCanWrite() {
			denied = rpc.Errorf(rpc.CodeReadOnly, "Android control was revoked or stream closed")
			return
		}
		s.takeLatestFrame()
		frame := s.displayedFrame
		g = androidAgentGrant{s, s.writerEpoch.Load(), s.generation.Load()}
		if !s.ready || s.err != nil || frame == nil || frame.image == nil || g.generation == 0 ||
			prior != nil && (prior.stream != g.stream || prior.epoch != g.epoch || prior.generation != g.generation) {
			denied = rpc.Errorf(rpc.CodeConflict, "Android screen or control changed; run observe again")
			return
		}
		videoSize = frame.image.Bounds().Size()
	})
	if err != nil {
		return androidAgentGrant{}, image.Point{}, err
	}
	if ctx.Err() != nil {
		return androidAgentGrant{}, image.Point{}, ctx.Err()
	}
	return g, videoSize, denied
}

func (a *app) ensurePhysicalSize(ctx context.Context, s *androidMirrorStream, gen uint64, videoSize image.Point) (image.Point, error) {
	if ps, ok := s.uiSnapshots.PhysicalSize(gen); ok {
		return ps, nil
	}
	if ps := s.physSize.Load(); ps != nil && ps.X > 0 && ps.Y > 0 {
		if ps.X == ps.Y || videoSize.X == videoSize.Y || (ps.X > ps.Y) == (videoSize.X > videoSize.Y) {
			return *ps, nil
		}
	}
	if s.deviceID != "" {
		if adb, server, err := androidassets.Paths(); err == nil {
			dev := androiddevice.Device{Bridge: androidmirror.Client{ADBPath: adb, ServerPath: server}, Serial: s.deviceID}
			if w, h, derr := dev.DisplaySize(ctx); derr == nil && w > 0 && h > 0 {
				pt := image.Pt(w, h)
				s.physSize.Store(&pt)
				return pt, nil
			}
		}
	}
	return image.Point{}, rpc.Errorf(rpc.CodeConflict, "unknown Android physical screen size; run observe first")
}

func (a *app) resolvePhysicalPoint(ctx context.Context, s *androidMirrorStream, gen uint64, videoSize image.Point, ref string, x, y *int) (physPt, videoPt image.Point, err error) {
	if ref != "" {
		node, physSize, rerr := s.uiSnapshots.ResolveRef(ref, gen)
		if rerr != nil {
			return image.Point{}, image.Point{}, rpc.Errorf(rpc.CodeConflict, "%s", rerr.Error())
		}
		center := node.Bounds.Center()
		vpt, verr := androidui.PhysicalToVideo(center, physSize, videoSize)
		if verr != nil {
			return image.Point{}, image.Point{}, rpc.Errorf(rpc.CodeConflict, "%s", verr.Error())
		}
		return center, vpt, nil
	}
	if x == nil || y == nil {
		return image.Point{}, image.Point{}, rpc.Errorf(rpc.CodeBadRequest, "provide an element ref (e.g. e1) or x and y coordinates")
	}
	physSize, perr := a.ensurePhysicalSize(ctx, s, gen, videoSize)
	if perr != nil {
		return image.Point{}, image.Point{}, perr
	}
	pt := image.Pt(*x, *y)
	vpt, verr := androidui.PhysicalToVideo(pt, physSize, videoSize)
	if verr != nil {
		return image.Point{}, image.Point{}, rpc.Errorf(rpc.CodeBadRequest, "%s", verr.Error())
	}
	return pt, vpt, nil
}

func (a *app) androidCtlWrite(ctx context.Context, p androidCtlRequest) (any, error) {
	// 先做静态参数校验，避免无效请求触发审批弹窗或改坏手机状态。
	if p.Action == "batch" {
		if len(p.Steps) == 0 || len(p.Steps) > 100 {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "batch requires 1 to 100 steps")
		}
		for i, st := range p.Steps {
			if err := validateStepStatic(st); err != nil {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "step %d (%s): %s", i+1, st.Action, err.Error())
			}
		}
	} else {
		single := androidBatchStep{
			Action: p.Action, Ref: p.Ref, X: p.X, Y: p.Y, EndX: p.EndX, EndY: p.EndY,
			Direction: p.Direction, DurationMs: p.DurationMs, Long: p.Long, Double: p.Double,
			Key: p.Key, Text: p.Text, Clear: p.Clear, Enter: p.Enter,
		}
		if err := validateStepStatic(single); err != nil {
			return nil, err
		}
	}

	grant, releaseOnce, err := a.acquireAndroidWriteGrant(ctx, p)
	if err != nil {
		return nil, err
	}
	if releaseOnce != nil {
		defer releaseOnce()
	}
	if !grant.stream.agentAction.TryLock() {
		return nil, rpc.Errorf(rpc.CodeConflict, "another Android action is in progress")
	}
	defer grant.stream.agentAction.Unlock()

	if p.Action == "batch" {
		return a.runAndroidBatch(ctx, p, grant)
	}
	step := androidBatchStep{
		Action:     p.Action,
		Ref:        p.Ref,
		X:          p.X,
		Y:          p.Y,
		EndX:       p.EndX,
		EndY:       p.EndY,
		Direction:  p.Direction,
		DurationMs: p.DurationMs,
		Long:       p.Long,
		Double:     p.Double,
		Key:        p.Key,
		Text:       p.Text,
		Clear:      p.Clear,
		Enter:      p.Enter,
	}
	detail, err := a.executeAndroidStep(ctx, p.Workspace, p.Terminal, grant, step)
	if err != nil {
		return nil, err
	}

	resp := map[string]any{"ok": true}
	for k, v := range detail {
		resp[k] = v
	}
	if p.wantObserve() {
		select {
		case <-ctx.Done():
		case <-time.After(80 * time.Millisecond):
			if obs, _, oerr := a.observeOnce(ctx, grant.stream, grant.stream.deviceID, androidui.FilterOptions{}); oerr == nil {
				resp["text"] = obs.Text
				resp["observation"] = obs
			} else {
				resp["observeError"] = oerr.Error()
			}
		}
	}
	return resp, nil
}

func (a *app) runAndroidBatch(ctx context.Context, p androidCtlRequest, grant androidAgentGrant) (any, error) {
	batchCtx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()

	completed := 0
	var stepResults []map[string]any
	var batchErr error
	var batchCode = rpc.CodeInternal
	for i, step := range p.Steps {
		if step.Action == "wait" {
			if _, _, err := a.checkAndroidWriteGrant(batchCtx, p.Workspace, p.Terminal, grant.stream, &grant); err != nil {
				batchErr = fmt.Errorf("step %d (wait): %s", i+1, err.Error())
				batchCode = rpcErrorCode(err)
				break
			}
			_, attempts, elapsed, werr := a.runWait(batchCtx, grant.stream, grant.stream.deviceID, step.Present, step.Absent, step.TimeoutMs, step.PollMs)
			if werr != nil {
				batchErr = fmt.Errorf("step %d (wait): %s", i+1, werr.Error())
				batchCode = rpcErrorCode(werr)
				break
			}
			stepResults = append(stepResults, map[string]any{"step": i + 1, "action": "wait", "attempts": attempts, "elapsedMs": elapsed.Milliseconds()})
			completed++
			continue
		}
		detail, serr := a.executeAndroidStep(batchCtx, p.Workspace, p.Terminal, grant, step)
		if serr != nil {
			batchErr = fmt.Errorf("step %d (%s): %s", i+1, step.Action, serr.Error())
			batchCode = rpcErrorCode(serr)
			break
		}
		detail["step"] = i + 1
		detail["action"] = step.Action
		stepResults = append(stepResults, detail)
		completed++
	}

	resp := map[string]any{
		"ok":        batchErr == nil,
		"completed": completed,
		"total":     len(p.Steps),
		"steps":     stepResults,
	}
	if batchErr != nil {
		resp["error"] = batchErr.Error()
	}
	if p.wantObserve() && batchCtx.Err() == nil {
		if obs, _, oerr := a.observeOnce(batchCtx, grant.stream, grant.stream.deviceID, androidui.FilterOptions{}); oerr == nil {
			resp["text"] = obs.Text
			resp["observation"] = obs
		} else {
			resp["observeError"] = oerr.Error()
		}
	}
	if batchErr != nil {
		// RPC 层在 err != nil 时不编码 result；把部分进度与最后页面树放进 rpc.Error.Data 供调用方读取。
		data, _ := json.Marshal(resp)
		return nil, &rpc.Error{Code: batchCode, Message: batchErr.Error(), Data: data}
	}
	return resp, nil
}

func rpcErrorCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) && re.Code != "" {
		return re.Code
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return rpc.CodeTimeout
	}
	return rpc.CodeInternal
}

func (a *app) executeAndroidStep(ctx context.Context, wsID, termID string, grant androidAgentGrant, step androidBatchStep) (map[string]any, error) {
	stepCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, videoSize, err := a.checkAndroidWriteGrant(stepCtx, wsID, termID, grant.stream, &grant)
	if err != nil {
		return nil, err
	}

	switch step.Action {
	case "tap":
		physPt, videoPt, err := a.resolvePhysicalPoint(stepCtx, grant.stream, grant.generation, videoSize, step.Ref, step.X, step.Y)
		if err != nil {
			return nil, err
		}
		grant.stream.setAgentCursorTap(videoPt, videoSize, grant.generation)
		if step.Double {
			if err := a.performTouchTap(stepCtx, wsID, termID, grant, videoPt, videoSize, 0); err != nil {
				return nil, err
			}
			select {
			case <-stepCtx.Done():
				return nil, stepCtx.Err()
			case <-time.After(90 * time.Millisecond):
			}
			if err := a.performTouchTap(stepCtx, wsID, termID, grant, videoPt, videoSize, 0); err != nil {
				return nil, err
			}
		} else {
			hold := time.Duration(0)
			if step.Long {
				hold = 600 * time.Millisecond
			}
			if err := a.performTouchTap(stepCtx, wsID, termID, grant, videoPt, videoSize, hold); err != nil {
				return nil, err
			}
		}
		return map[string]any{"x": physPt.X, "y": physPt.Y}, nil

	case "swipe":
		dur := 300 * time.Millisecond
		if step.DurationMs != nil {
			dur = time.Duration(*step.DurationMs) * time.Millisecond
		}
		var startV, endV image.Point
		if step.Direction != "" {
			w, h := videoSize.X, videoSize.Y
			switch strings.ToLower(step.Direction) {
			case "up":
				startV, endV = image.Pt(w/2, h*4/5), image.Pt(w/2, h/5)
			case "down":
				startV, endV = image.Pt(w/2, h/5), image.Pt(w/2, h*4/5)
			case "left":
				startV, endV = image.Pt(w*4/5, h/2), image.Pt(w/5, h/2)
			case "right":
				startV, endV = image.Pt(w/5, h/2), image.Pt(w*4/5, h/2)
			}
		} else {
			var err1, err2 error
			_, startV, err1 = a.resolvePhysicalPoint(stepCtx, grant.stream, grant.generation, videoSize, "", step.X, step.Y)
			_, endV, err2 = a.resolvePhysicalPoint(stepCtx, grant.stream, grant.generation, videoSize, "", step.EndX, step.EndY)
			if err1 != nil {
				return nil, err1
			}
			if err2 != nil {
				return nil, err2
			}
		}
		grant.stream.setAgentCursorSwipe(startV, endV, videoSize, grant.generation, dur)
		if err := a.performTouchSwipe(stepCtx, wsID, termID, grant, startV, endV, videoSize, dur); err != nil {
			return nil, err
		}
		return map[string]any{}, nil

	case "key":
		code := androidAgentKeys[step.Key]
		if err := a.sendAgentInput(stepCtx, wsID, termID, grant, androidInput{kind: androidKey, key: code}, true); err != nil {
			return nil, err
		}
		return map[string]any{"key": step.Key}, nil

	case "fill":
		var targetTextLen int
		if step.Ref != "" {
			if n, _, rerr := grant.stream.uiSnapshots.ResolveRef(step.Ref, grant.generation); rerr == nil {
				targetTextLen = utf8.RuneCountInString(n.Text)
			}
		}
		if step.Ref != "" || (step.X != nil && step.Y != nil) {
			_, videoPt, err := a.resolvePhysicalPoint(stepCtx, grant.stream, grant.generation, videoSize, step.Ref, step.X, step.Y)
			if err != nil {
				return nil, err
			}
			grant.stream.setAgentCursorTap(videoPt, videoSize, grant.generation)
			if err := a.performTouchTap(stepCtx, wsID, termID, grant, videoPt, videoSize, 0); err != nil {
				return nil, err
			}
			select {
			case <-stepCtx.Done():
				return nil, stepCtx.Err()
			case <-time.After(120 * time.Millisecond):
			}
		}
		if step.Clear {
			if err := a.sendAgentInput(stepCtx, wsID, termID, grant, androidInput{kind: androidKey, key: 123}, true); err != nil {
				return nil, err
			}
			delCount := max(targetTextLen+4, 32)
			if delCount > 120 {
				delCount = 120
			}
			// 单次主线程入队批量退格，避免循环触发几十次 onMain 往返。
			receipt := make(chan error, 1)
			if _, _, err := a.checkAndroidWriteGrant(stepCtx, wsID, termID, grant.stream, &grant); err != nil {
				return nil, err
			}
			if err := a.onMain(stepCtx, func() {
				for i := 0; i < delCount; i++ {
					ev := androidInput{
						kind:         androidKey,
						key:          67,
						agentEpoch:   grant.epoch,
						generation:   grant.generation,
						agentContext: stepCtx,
					}
					if i == delCount-1 {
						ev.receipt = receipt
					}
					grant.stream.inputs.add(ev)
				}
			}); err != nil {
				return nil, err
			}
			select {
			case err := <-receipt:
				if err != nil {
					return nil, err
				}
			case <-grant.stream.done:
				return nil, context.Canceled
			case <-stepCtx.Done():
				return nil, stepCtx.Err()
			}
		}
		if step.Text != "" {
			if err := a.sendAgentInput(stepCtx, wsID, termID, grant, androidInput{kind: androidPaste, text: step.Text}, true); err != nil {
				return nil, err
			}
		}
		if step.Enter {
			if err := a.sendAgentInput(stepCtx, wsID, termID, grant, androidInput{kind: androidKey, key: androidAgentKeys["enter"]}, true); err != nil {
				return nil, err
			}
		}
		return map[string]any{}, nil

	default:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unknown Android step action %q", step.Action)
	}
}

func (a *app) sendAgentInput(ctx context.Context, wsID, termID string, g androidAgentGrant, input androidInput, wait bool) error {
	input.agentEpoch = g.epoch
	input.generation = g.generation
	input.agentContext = ctx
	if wait {
		input.receipt = make(chan error, 1)
	}
	if _, _, err := a.checkAndroidWriteGrant(ctx, wsID, termID, g.stream, &g); err != nil {
		return err
	}
	if err := a.onMain(ctx, func() { g.stream.inputs.add(input) }); err != nil || !wait {
		return err
	}
	select {
	case err := <-input.receipt:
		if errors.Is(err, context.Canceled) && ctx.Err() == nil {
			return rpc.Errorf(rpc.CodeConflict, "Android screen or control changed; run observe again")
		}
		return err
	case <-g.stream.done:
		return context.Canceled
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *app) performTouchTap(ctx context.Context, wsID, termID string, g androidAgentGrant, pt, size image.Point, hold time.Duration) (err error) {
	e := androidInput{kind: androidTouch, touch: androidmirror.Down, point: pt, size: size}
	defer func() {
		if err != nil {
			// 补齐当前代次与写入纪元，确保 Cancel 不会被 writeInputs 过滤丢弃导致触点卡死按下态。
			e.touch, e.agentEpoch, e.generation, e.agentContext = androidmirror.Cancel, g.epoch, g.generation, nil
			cleanup, cancel := context.WithTimeout(a.windowOwner().windowContext(), time.Second)
			defer cancel()
			_ = a.onMain(cleanup, func() { g.stream.inputs.add(e) })
		}
	}()
	if err = a.sendAgentInput(ctx, wsID, termID, g, e, true); err != nil {
		return err
	}
	if hold > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-g.stream.done:
			return context.Canceled
		case <-time.After(hold):
		}
	}
	e.touch = androidmirror.Up
	return a.sendAgentInput(ctx, wsID, termID, g, e, true)
}

func (a *app) performTouchSwipe(ctx context.Context, wsID, termID string, g androidAgentGrant, start, end, size image.Point, duration time.Duration) (err error) {
	e := androidInput{kind: androidTouch, touch: androidmirror.Down, point: start, size: size}
	defer func() {
		if err != nil {
			e.touch, e.agentEpoch, e.generation, e.agentContext = androidmirror.Cancel, g.epoch, g.generation, nil
			cleanup, cancel := context.WithTimeout(a.windowOwner().windowContext(), time.Second)
			defer cancel()
			_ = a.onMain(cleanup, func() { g.stream.inputs.add(e) })
		}
	}()
	if err = a.sendAgentInput(ctx, wsID, termID, g, e, true); err != nil {
		return err
	}
	began := time.Now()
	tick := time.NewTicker(16 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-g.stream.done:
			return context.Canceled
		case <-tick.C:
		}
		elapsed := time.Since(began)
		if elapsed >= duration {
			break
		}
		f := float64(elapsed) / float64(duration)
		e.touch = androidmirror.Move
		e.point = start.Add(image.Pt(int(float64(end.X-start.X)*f), int(float64(end.Y-start.Y)*f)))
		if err = a.sendAgentInput(ctx, wsID, termID, g, e, false); err != nil {
			return err
		}
	}
	e.point = end
	e.touch = androidmirror.Up
	return a.sendAgentInput(ctx, wsID, termID, g, e, true)
}
