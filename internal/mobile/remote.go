package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"posse/internal/errtext"
)

const (
	remoteListTimeout    = 5 * time.Second
	remoteParamLimit     = 4 << 10
	remoteAuthReplyLimit = 16 << 10
	remoteEventBuf       = 32
)

// RemoteHostSummary 是主 Mac 暴露给手机端的只读 SSH 远程机摘要（不含本机程序路径或敏感配置）。
type RemoteHostSummary struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Target          string `json:"target"`
	User            string `json:"user,omitempty"`
	Port            int    `json:"port,omitempty"`
	Icon            string `json:"icon,omitempty"`
	Avatar          string `json:"avatar,omitempty"`
	RemotePublicKey string `json:"remotePublicKey,omitempty"`
}

// RemotePairEvent 是主 Mac 一键接入远端机作业推送给手机流的事件帧。
type RemotePairEvent struct {
	Type            string    `json:"type"` // started | stage | prompt | promptDismiss | paired | error
	JobID           string    `json:"jobId"`
	HostID          string    `json:"hostId,omitempty"`
	HostName        string    `json:"hostName,omitempty"`
	Stage           string    `json:"stage,omitempty"`
	Progress        float64   `json:"progress,omitempty"`
	PromptID        string    `json:"promptId,omitempty"`
	Kind            string    `json:"kind,omitempty"` // secret | confirm | notify
	Text            string    `json:"text,omitempty"`
	Code            string    `json:"code,omitempty"`
	Message         string    `json:"message,omitempty"`
	RemotePublicKey string    `json:"remotePublicKey,omitempty"`
	PairCode        string    `json:"pairCode,omitempty"`
	Endpoint        string    `json:"endpoint,omitempty"`
	Endpoints       []string  `json:"endpoints,omitempty"`
	Quic            *QUICInfo `json:"quic,omitempty"`
	QuicError       string    `json:"quicError,omitempty"`
	RelayError      string    `json:"relayError,omitempty"`
	LegacyPair      bool      `json:"legacyPair,omitempty"`
	Platform        string    `json:"platform,omitempty"`
	Arch            string    `json:"arch,omitempty"`
	Edition         string    `json:"edition,omitempty"`
	Managed         bool      `json:"managed,omitempty"`
	Version         string    `json:"version,omitempty"`
	TailscaleState  string    `json:"tailscaleState,omitempty"`
	TailscaleIP     string    `json:"tailscaleIp,omitempty"`
	RelayConfigured bool      `json:"relayConfigured,omitempty"`
	RelayState      string    `json:"relayState,omitempty"`
}

// RemotePairStream 表示一次远程配对作业的有序事件流句柄。
// 提供者在锁内先排入快照帧再开放实时帧，确保 started 严格在首帧；终态在 AckTerminal 确认写流成功前不得销毁。
type RemotePairStream struct {
	JobID       string
	Events      <-chan RemotePairEvent
	Done        <-chan struct{}
	AckTerminal func()
	Detach      func()
}

// RemoteHostProvider 是可选接口，供主 Mac 常驻进程向声明 posse.remote.v1 的手机暴露只读 SSH 主机列表与托管配对作业。
type RemoteHostProvider interface {
	ListRemoteHosts(ctx context.Context) ([]RemoteHostSummary, error)
	StartRemotePair(ownerKey, deviceID, hostID string) (*RemotePairStream, error)
	AttachRemotePair(jobID, ownerKey string) (*RemotePairStream, error)
	ReplyRemoteAuth(jobID, ownerKey, promptID string, accepted bool, answer string) error
	CancelRemotePair(jobID, ownerKey string) error
}

// remoteOwnerKey 严格绑定 E2EE 握手认证的设备 ID，不采信客户端在 capabilities 中自报的 phone.id。
// 同一配对令牌在 WS 与 QUIC 间切线时 c.deviceID 保持一致，可直接续订。
func (c *conn) remoteOwnerKey() (ownerKey string, deviceID string) {
	return "d:" + c.deviceID, c.deviceID
}

func (c *conn) remoteProvider(method string) (RemoteHostProvider, error) {
	if !c.hasCapability("posse.remote.v1") {
		return nil, errorf("method_not_found", "Unknown method: %s", method)
	}
	p, ok := c.srv.host.(RemoteHostProvider)
	if !ok {
		return nil, errorf("method_not_found", "Unknown method: %s", method)
	}
	return p, nil
}

func (c *conn) dispatchRemoteList(id string, raw json.RawMessage) error {
	p, err := c.remoteProvider("posse.remote.list")
	if err != nil {
		return err
	}
	if len(raw) > remoteParamLimit {
		return errorf("bad_params", "invalid remote host parameters")
	}
	if _, ok := parseStrictObject(raw, map[string]bool{}); !ok {
		return errorf("bad_params", "invalid remote host parameters")
	}
	return c.async(id, func() error {
		ctx, cancel := context.WithTimeout(c.ctx, remoteListTimeout)
		defer cancel()
		hosts, err := p.ListRemoteHosts(ctx)
		if err != nil {
			c.replyOrFail(id, nil, err)
			return nil
		}
		if hosts == nil {
			hosts = []RemoteHostSummary{}
		}
		return c.reply(id, map[string]any{"hosts": hosts})
	})
}

func (c *conn) dispatchRemotePair(id string, raw json.RawMessage) error {
	p, err := c.remoteProvider("posse.remote.pair")
	if err != nil {
		return err
	}
	if len(raw) > remoteParamLimit {
		return errorf("bad_params", "invalid remote host parameters")
	}
	fields, ok := parseStrictObject(raw, map[string]bool{"hostId": true})
	if !ok {
		return errorf("bad_params", "invalid remote host parameters")
	}
	rawHostID, has := fields["hostId"]
	if !has {
		return errorf("bad_params", "invalid remote host parameters")
	}
	var hostID string
	if err := json.Unmarshal(rawHostID, &hostID); err != nil {
		return errorf("bad_params", "invalid remote host parameters")
	}
	hostID = strings.TrimSpace(hostID)
	if hostID == "" || len(hostID) > 128 {
		return errorf("bad_params", "invalid remote host parameters")
	}

	ownerKey, devID := c.remoteOwnerKey()
	st, err := p.StartRemotePair(ownerKey, devID, hostID)
	if err != nil {
		return remotePairError(err)
	}
	streamCtx, streamGen := c.startKeyedStream(id)
	go c.pumpRemotePair(streamCtx, id, streamGen, st)
	return nil
}

func (c *conn) dispatchRemoteAttach(id string, raw json.RawMessage) error {
	p, err := c.remoteProvider("posse.remote.attach")
	if err != nil {
		return err
	}
	if len(raw) > remoteParamLimit {
		return errorf("bad_params", "invalid remote host parameters")
	}
	fields, ok := parseStrictObject(raw, map[string]bool{"jobId": true})
	if !ok {
		return errorf("bad_params", "invalid remote host parameters")
	}
	rawJobID, has := fields["jobId"]
	if !has {
		return errorf("bad_params", "invalid remote host parameters")
	}
	var jobID string
	if err := json.Unmarshal(rawJobID, &jobID); err != nil {
		return errorf("bad_params", "invalid remote host parameters")
	}
	jobID = strings.TrimSpace(jobID)
	if jobID == "" || len(jobID) > 128 {
		return errorf("bad_params", "invalid remote host parameters")
	}

	ownerKey, _ := c.remoteOwnerKey()
	st, err := p.AttachRemotePair(jobID, ownerKey)
	if err != nil {
		return remotePairError(err)
	}
	streamCtx, streamGen := c.startKeyedStream(id)
	go c.pumpRemotePair(streamCtx, id, streamGen, st)
	return nil
}

func (c *conn) dispatchRemoteAuthReply(id string, raw json.RawMessage) error {
	p, err := c.remoteProvider("posse.remote.authReply")
	if err != nil {
		return err
	}
	if len(raw) > remoteAuthReplyLimit {
		return errorf("bad_params", "invalid remote auth reply parameters")
	}
	fields, ok := parseStrictObject(raw, map[string]bool{
		"jobId":    true,
		"promptId": true,
		"accepted": true,
		"answer":   true,
	})
	if !ok {
		return errorf("bad_params", "invalid remote auth reply parameters")
	}
	var jobID, promptID, answer string
	var accepted *bool
	if v, ok := fields["jobId"]; !ok || json.Unmarshal(v, &jobID) != nil {
		return errorf("bad_params", "invalid remote auth reply parameters")
	}
	if v, ok := fields["promptId"]; !ok || json.Unmarshal(v, &promptID) != nil {
		return errorf("bad_params", "invalid remote auth reply parameters")
	}
	if v, ok := fields["accepted"]; !ok || json.Unmarshal(v, &accepted) != nil || accepted == nil {
		return errorf("bad_params", "invalid remote auth reply parameters")
	}
	if v, ok := fields["answer"]; ok {
		if json.Unmarshal(v, &answer) != nil {
			return errorf("bad_params", "invalid remote auth reply parameters")
		}
	}
	jobID = strings.TrimSpace(jobID)
	promptID = strings.TrimSpace(promptID)
	if jobID == "" || promptID == "" || len(jobID) > 128 || len(promptID) > 128 {
		return errorf("bad_params", "invalid remote auth reply parameters")
	}

	ownerKey, _ := c.remoteOwnerKey()
	if err := p.ReplyRemoteAuth(jobID, ownerKey, promptID, *accepted, answer); err != nil {
		return remotePairError(err)
	}
	return c.reply(id, map[string]any{"ok": true})
}

func (c *conn) dispatchRemoteCancel(id string, raw json.RawMessage) error {
	p, err := c.remoteProvider("posse.remote.cancel")
	if err != nil {
		return err
	}
	if len(raw) > remoteParamLimit {
		return errorf("bad_params", "invalid remote host parameters")
	}
	fields, ok := parseStrictObject(raw, map[string]bool{"jobId": true})
	if !ok {
		return errorf("bad_params", "invalid remote host parameters")
	}
	var jobID string
	if v, ok := fields["jobId"]; !ok || json.Unmarshal(v, &jobID) != nil {
		return errorf("bad_params", "invalid remote host parameters")
	}
	jobID = strings.TrimSpace(jobID)
	if jobID == "" || len(jobID) > 128 {
		return errorf("bad_params", "invalid remote host parameters")
	}

	ownerKey, _ := c.remoteOwnerKey()
	if err := p.CancelRemotePair(jobID, ownerKey); err != nil {
		return remotePairError(err)
	}
	return c.reply(id, map[string]any{"canceled": true})
}

func (c *conn) pumpRemotePair(ctx contextDone, id string, gen uint64, st *RemotePairStream) {
	if st != nil && st.Detach != nil {
		defer st.Detach()
	}
	defer c.endStreamGen(id, gen)
	if st == nil {
		return
	}
	lang := c.language()

	send := func(ev RemotePairEvent) bool {
		if ev.Message != "" {
			ev.Message = errtext.MessageIn(lang, ev.Message)
		}
		if ev.QuicError != "" {
			ev.QuicError = errtext.MessageIn(lang, ev.QuicError)
		}
		if ev.RelayError != "" {
			ev.RelayError = errtext.MessageIn(lang, ev.RelayError)
		}
		return c.stream(id, ev) == nil
	}

	ack := func() {
		if st.AckTerminal != nil {
			st.AckTerminal()
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-st.Events:
			if !ok {
				return
			}
			if !send(ev) {
				return
			}
			if ev.Type == "paired" || ev.Type == "error" {
				ack()
				return
			}
		case <-st.Done:
			// 作业已结束：排空缓冲通道中可能已送达的终态事件再关闭流；仅在写流成功后确认清除终态。
			for {
				select {
				case <-ctx.Done():
					return
				case ev, ok := <-st.Events:
					if !ok {
						return
					}
					if !send(ev) {
						return
					}
					if ev.Type == "paired" || ev.Type == "error" {
						ack()
						return
					}
				default:
					return
				}
			}
		}
	}
}

func remotePairError(err error) error {
	var re *rpcError
	if errors.As(err, &re) {
		return re
	}
	return errorf("failed", "%v", err)
}

// ErrorfRemote 供常驻进程返回带明确错误码的远程配对错误（例如 busy / not_found）。
func ErrorfRemote(code, format string, args ...any) error {
	return errorf(code, format, args...)
}
