package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"time"

	"posse/internal/rpc"
)

// SessionChatStream 是 session.chat.subscribe 打开后的客户端流读取器。
type SessionChatStream struct {
	Init rpc.SessionChatSubscribeInit
	conn net.Conn
	r    *bufio.Reader
}

// SessionChatPage 读取一页会话消息（最新页、before 翻旧页或 since 增量追平）。
func (c *Client) SessionChatPage(ctx context.Context, p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
	var out rpc.SessionChatPageResult
	err := c.Call(ctx, "session.chat.page", p, &out)
	return out, err
}

// SessionChatPending 查询目标终端输入框是否仍滞留未提交文本。
func (c *Client) SessionChatPending(ctx context.Context, terminalID, text string) (bool, error) {
	var out rpc.SessionChatPendingResult
	err := c.Call(ctx, "session.chat.pending", rpc.SessionChatPendingParams{
		Terminal: terminalID,
		Text:     text,
	}, &out)
	return out.Pending, err
}

// SessionChatSend 从桌面对话视图向目标终端发送经过清洗的用户消息或控制键。
func (c *Client) SessionChatSend(ctx context.Context, p rpc.SessionChatSendParams) (rpc.SessionChatSendResult, error) {
	var out rpc.SessionChatSendResult
	err := c.Call(ctx, "session.chat.send", p, &out)
	return out, err
}

// SessionChatContext 读取活跃会话的上下文窗口构成明细（分项用量、自动压缩余量与已加载工具/技能/记忆清单）。
func (c *Client) SessionChatContext(ctx context.Context, p rpc.SessionChatContextParams) (rpc.SessionChatContextResult, error) {
	var out rpc.SessionChatContextResult
	err := c.Call(ctx, "session.chat.context", p, &out)
	return out, err
}

// SessionChatImage 按 daemon 签发句柄按需读取并缩放会话图片（本机、远端与历史回看共用）。
func (c *Client) SessionChatImage(ctx context.Context, ref string, maxPx int) (rpc.SessionChatImageResult, error) {
	var out rpc.SessionChatImageResult
	err := c.Call(ctx, "session.chat.image", rpc.SessionChatImageParams{
		Ref:   ref,
		MaxPx: maxPx,
	}, &out)
	return out, err
}

// SessionChatPermission 切换普通活跃终端的权限档位并原地重启续接当前会话。
func (c *Client) SessionChatPermission(ctx context.Context, p rpc.SessionChatPermissionParams) (rpc.SessionChatPermissionResult, error) {
	var out rpc.SessionChatPermissionResult
	err := c.Call(ctx, "session.chat.permission", p, &out)
	return out, err
}

// SessionChatQueueEnqueue 将待发消息加入终端的常驻发送队列。
func (c *Client) SessionChatQueueEnqueue(ctx context.Context, p rpc.SessionChatQueueEnqueueParams) (rpc.SessionChatQueueResult, error) {
	var out rpc.SessionChatQueueResult
	err := c.Call(ctx, "session.chat.queue.enqueue", p, &out)
	return out, err
}

// SessionChatQueueRemove 移除整条排队消息，或仅移出该条中的某张附件。
func (c *Client) SessionChatQueueRemove(ctx context.Context, p rpc.SessionChatQueueRemoveParams) (rpc.SessionChatQueueResult, error) {
	var out rpc.SessionChatQueueResult
	err := c.Call(ctx, "session.chat.queue.remove", p, &out)
	return out, err
}

// SessionChatQueueSendNow 立即发送指定排队消息（运行中时先中断再发送）。
func (c *Client) SessionChatQueueSendNow(ctx context.Context, p rpc.SessionChatQueueSendNowParams) (rpc.SessionChatQueueResult, error) {
	var out rpc.SessionChatQueueResult
	err := c.Call(ctx, "session.chat.queue.sendNow", p, &out)
	return out, err
}

// SessionChatQueueResume 恢复暂停的发送队列，并在终端空闲时继续顺序出队。
func (c *Client) SessionChatQueueResume(ctx context.Context, p rpc.SessionChatQueueResumeParams) (rpc.SessionChatQueueResult, error) {
	var out rpc.SessionChatQueueResult
	err := c.Call(ctx, "session.chat.queue.resume", p, &out)
	return out, err
}

// PermissionDecide 对挂起中的权限审批请求作出人工裁决，并返回是否由本次裁决生效及可选的既有终态回显。
func (c *Client) PermissionDecide(ctx context.Context, permID, behavior string) (rpc.PermissionDecideResult, error) {
	var out rpc.PermissionDecideResult
	err := c.Call(ctx, "permission.decide", map[string]any{
		"permId":   permID,
		"behavior": behavior,
	}, &out)
	return out, err
}

// OpenSessionChat 打开 session.chat.subscribe 实时增量会话流。
func (c *Client) OpenSessionChat(ctx context.Context, p rpc.SessionChatSubscribeParams) (*SessionChatStream, error) {
	var init rpc.SessionChatSubscribeInit
	conn, r, err := c.Open(ctx, "session.chat.subscribe", p, &init)
	if err != nil {
		return nil, err
	}
	return &SessionChatStream{Init: init, conn: conn, r: r}, nil
}

// Next 在 timeout 时限内读取下一帧 NDJSON；ctx 取消或连接关闭时返回错误。
func (s *SessionChatStream) Next(ctx context.Context, timeout time.Duration) (rpc.SessionChatFrame, error) {
	if s == nil || s.conn == nil || s.r == nil {
		return rpc.SessionChatFrame{}, io.EOF
	}
	if ctx != nil {
		stop := context.AfterFunc(ctx, func() { _ = s.conn.Close() })
		defer stop()
	}
	if timeout > 0 {
		_ = s.conn.SetReadDeadline(time.Now().Add(timeout))
	} else {
		_ = s.conn.SetReadDeadline(time.Time{})
	}
	line, err := s.r.ReadBytes('\n')
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return rpc.SessionChatFrame{}, ctx.Err()
		}
		return rpc.SessionChatFrame{}, err
	}
	var frame rpc.SessionChatFrame
	if err := json.Unmarshal(line, &frame); err != nil {
		return rpc.SessionChatFrame{}, errors.New("decode session chat frame: " + err.Error())
	}
	return frame, nil
}

// Close 关闭底层流连接。
func (s *SessionChatStream) Close() error {
	if s == nil || s.conn == nil {
		return nil
	}
	return s.conn.Close()
}
