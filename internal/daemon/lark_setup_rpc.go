package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"time"

	"posse/internal/lark"
	"posse/internal/rpc"
)

// larkSetupAuthEvent 是 lark.setup.auth 流式 RPC 推送给桌面端与 CLI 的授权进度帧。
type larkSetupAuthEvent struct {
	Kind   string                   `json:"kind"` // waiting | done | expired | error
	Result *lark.AuthCompleteResult `json:"result,omitempty"`
	Error  string                   `json:"error,omitempty"`
}

// larkSetupDoctor 一次性探测 Node、lark-cli、已配置 profile、必需 User Scope 与 stop-slop / 口吻文件状态。
func (d *Daemon) larkSetupDoctor(ctx context.Context, raw json.RawMessage) (any, error) {
	callerInfo, _ := d.resolveRoleCaller(ctx, "")
	if callerInfo.IsReadOnly {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "read-only session cannot run lark.setup.doctor")
	}
	var p struct {
		Profile   string `json:"profile,omitempty"`
		StylePath string `json:"stylePath,omitempty"`
	}
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	if callerInfo.FromPeerPID && strings.TrimSpace(p.StylePath) != "" {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "managed terminal cannot specify custom stylePath")
	}
	dctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return lark.InspectSetupDoctor(dctx, d.larkClient(), p.Profile, p.StylePath), nil
}

// larkSetupImportProfile 安全追加或轮换本机 lark-cli profile（stdin 传 Secret，严禁托管终端调用）。
func (d *Daemon) larkSetupImportProfile(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "lark.setup.importProfile"); err != nil {
		return nil, err
	}
	var p lark.ImportProfileParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	rawSecret := p.AppSecret
	trimmedSecret := strings.TrimSpace(rawSecret)
	defer func() {
		p.AppSecret = ""
		rawSecret = ""
		trimmedSecret = ""
	}()

	sc, ok := d.larkClient().(lark.SetupClient)
	if !ok {
		return nil, rpc.Errorf(rpc.CodeInternal, "lark setup client is unavailable")
	}
	cctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	res, err := sc.ImportProfile(cctx, p)
	if err != nil {
		msg := lark.ScrubSecret(lark.ScrubSecret(err.Error(), rawSecret), trimmedSecret)
		if isLarkSetupBadRequest(msg) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", msg)
		}
		if strings.Contains(msg, "already exists for a different app") {
			return nil, rpc.Errorf(rpc.CodeConflict, "%s", msg)
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "%s", msg)
	}
	if res.Rotated {
		if gw := d.larkGateway(); gw != nil {
			gw.NotifyProfileReauthed(res.ProfileName)
		}
	}
	return res, nil
}

func writeSetupAuthFrame(conn net.Conn, enc *json.Encoder, ev larkSetupAuthEvent) error {
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return enc.Encode(ev)
}

// larkSetupAuth 通过流式 RPC 驱动 split-flow OAuth 设备码授权：
// 首行回复返回 verificationUrl 与 deviceCode，随后按 NDJSON 帧推送等待心跳与最终结果；客户端断开立即取消底层轮询子进程。
func (d *Daemon) larkSetupAuth(ctx context.Context, raw json.RawMessage, conn net.Conn, _ *bufio.Reader) error {
	if err := d.deskRejectTerminalPeer(ctx, "lark.setup.auth"); err != nil {
		return err
	}
	var p struct {
		Profile string   `json:"profile"`
		Scopes  []string `json:"scopes,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return err
	}
	profile := strings.TrimSpace(p.Profile)
	if err := lark.ValidateProfileName(profile); err != nil {
		return rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
	}
	sc, ok := d.larkClient().(lark.SetupClient)
	if !ok {
		return rpc.Errorf(rpc.CodeInternal, "lark setup client is unavailable")
	}

	startCtx, startCancel := context.WithTimeout(ctx, 20*time.Second)
	startRes, err := sc.StartUserAuth(startCtx, profile, p.Scopes)
	startCancel()
	if err != nil {
		return rpc.Errorf(rpc.CodeInternal, "start Feishu authorization: %v", err)
	}

	rpc.WriteResult(conn, startRes)
	_ = conn.SetWriteDeadline(time.Time{})
	enc := json.NewEncoder(conn)

	timeout := time.Duration(startRes.ExpiresIn) * time.Second
	if timeout < 60*time.Second {
		timeout = 5 * time.Minute
	}
	if timeout > 15*time.Minute {
		timeout = 15 * time.Minute
	}
	pollCtx, pollCancel := context.WithTimeout(ctx, timeout)
	defer pollCancel()

	// 监控对端主动关闭连接，及时取消并杀掉后台 lark-cli --device-code 进程组。
	peerClosed := make(chan struct{})
	go func() {
		defer close(peerClosed)
		buf := make([]byte, 16)
		for {
			if _, rerr := conn.Read(buf); rerr != nil {
				pollCancel()
				return
			}
		}
	}()

	type doneMsg struct {
		res lark.AuthCompleteResult
		err error
	}
	doneCh := make(chan doneMsg, 1)
	go func() {
		res, cerr := sc.CompleteUserAuth(pollCtx, profile, startRes.DeviceCode)
		doneCh <- doneMsg{res: res, err: cerr}
	}()

	exiting := d.exitDone()
	hb := time.NewTicker(15 * time.Second)
	defer hb.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-exiting:
			pollCancel()
			_ = writeSetupAuthFrame(conn, enc, larkSetupAuthEvent{Kind: "error", Error: "daemon is shutting down"})
			return nil
		case <-peerClosed:
			return nil
		case <-hb.C:
			if err := writeSetupAuthFrame(conn, enc, larkSetupAuthEvent{Kind: "waiting"}); err != nil {
				pollCancel()
				return nil
			}
		case msg := <-doneCh:
			if msg.err != nil {
				low := strings.ToLower(msg.err.Error())
				kind := "error"
				if errors.Is(msg.err, context.DeadlineExceeded) || strings.Contains(low, "expired") || strings.Contains(low, "timeout") {
					kind = "expired"
				}
				_ = writeSetupAuthFrame(conn, enc, larkSetupAuthEvent{Kind: kind, Error: msg.err.Error()})
				return nil
			}
			if msg.res.OwnerOpenID != "" {
				d.backfillLarkBotOwner(profile, msg.res.OwnerOpenID)
			}
			if gw := d.larkGateway(); gw != nil {
				gw.NotifyProfileReauthed(profile)
			}
			_ = writeSetupAuthFrame(conn, enc, larkSetupAuthEvent{Kind: "done", Result: &msg.res})
			return nil
		}
	}
}

// larkBotTestCard 由正在运行的 Bot 长连接网关向主人发一张测试卡验证 card.action.trigger 回调闭环（Phase 2）。
func (d *Daemon) larkBotTestCard(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "lark.bots.testCard"); err != nil {
		return nil, err
	}
	var p struct {
		BotID string `json:"botId"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	botID := strings.TrimSpace(p.BotID)
	if botID == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "bot ID is required")
	}
	gw := d.larkGateway()
	if gw == nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "lark gateway not running")
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	msgID, err := gw.SendTestCard(cctx, botID)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
	}
	return map[string]any{"sent": true, "messageId": msgID}, nil
}

// larkStyleInitSkeleton 按需创建 ~/.config/stop-slop-zh/chat-style.md 的空章节骨架（已存在则不覆盖），严禁托管终端或只读会话调用。
func (d *Daemon) larkStyleInitSkeleton(ctx context.Context, raw json.RawMessage) (any, error) {
	if callerInfo, _ := d.resolveRoleCaller(ctx, ""); callerInfo.IsReadOnly {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "read-only session cannot initialize style profile")
	}
	if err := d.deskRejectTerminalPeer(ctx, "lark.style.initSkeleton"); err != nil {
		return nil, err
	}
	var p struct {
		Content string `json:"content,omitempty"`
	}
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	path, created, err := lark.EnsureStyleProfileSkeleton("", p.Content)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
	}
	return map[string]any{
		"path":    path,
		"created": created,
		"status":  lark.InspectStyleStatus(path),
	}, nil
}

// larkStyleInstallStopSlop 从官方 GitHub Release 下载预编译 stop-slop 并强制校验 SHA-256 后安装到 ~/.local/bin/stop-slop。
func (d *Daemon) larkStyleInstallStopSlop(ctx context.Context, _ json.RawMessage) (any, error) {
	if callerInfo, _ := d.resolveRoleCaller(ctx, ""); callerInfo.IsReadOnly {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "read-only session cannot install stop-slop")
	}
	if err := d.deskRejectTerminalPeer(ctx, "lark.style.installStopSlop"); err != nil {
		return nil, err
	}
	ictx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	res, err := lark.InstallStopSlop(ictx, lark.InstallStopSlopOptions{})
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "%s", err.Error())
	}
	return res, nil
}

// larkStyleSample 从个人飞书分身采样经 ID + 前缀双保险排除代发并脱敏的本人回复，仅返回给用户预览与隐私确认。
func (d *Daemon) larkStyleSample(ctx context.Context, raw json.RawMessage) (any, error) {
	if callerInfo, _ := d.resolveRoleCaller(ctx, ""); callerInfo.IsReadOnly {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "read-only session cannot sample Feishu messages")
	}
	if err := d.deskRejectTerminalPeer(ctx, "lark.style.sample"); err != nil {
		return nil, err
	}
	var p lark.StyleSampleParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	gw := d.larkGateway()
	if gw == nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "lark gateway not running")
	}
	sctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	res, err := gw.SampleUserStyleMessages(sctx, p)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
	}
	return res, nil
}

// backfillLarkBotOwner 在某个 profile 完成授权后，为使用该 profile 且尚未记录专属 OwnerOpenID 的连接补全命名空间主人 ID。
func (d *Daemon) backfillLarkBotOwner(profile, ownerOpenID string) {
	profile = strings.TrimSpace(profile)
	ownerOpenID = strings.TrimSpace(ownerOpenID)
	if profile == "" || ownerOpenID == "" {
		return
	}
	d.lark.cfgMu.Lock()
	defer d.lark.cfgMu.Unlock()
	cfg, err := lark.LoadConfig(d.cfg.Home)
	if err != nil || cfg.IsReadOnlyFutureVersion() {
		return
	}
	changed := false
	for i := range cfg.Bots {
		if strings.TrimSpace(cfg.Bots[i].Profile) == profile && strings.TrimSpace(cfg.Bots[i].OwnerOpenID) == "" {
			cfg.Bots[i].OwnerOpenID = ownerOpenID
			changed = true
		}
	}
	if !changed {
		return
	}
	if err := d.saveLarkConfigLocked(&cfg); err == nil {
		d.reloadLarkGateway(cfg)
	}
}

func isLarkSetupBadRequest(msg string) bool {
	for _, sub := range []string{
		"is required",
		"is too long",
		"invalid profile name",
		"invalid app ID",
		"invalid brand",
		"invalid import mode",
		"must not contain control characters",
	} {
		if strings.Contains(msg, sub) {
			return true
		}
	}
	return false
}
