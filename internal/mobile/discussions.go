package mobile

import (
	"context"
	"encoding/json"
	"posse/internal/errtext"
	"time"
)

// DiscussionMethods 是手机协议允许透传给宿主机讨论处理器的 RPC 方法白名单。
var DiscussionMethods = []string{
	"discussion.list",
	"discussion.show",
	"discussion.search",
	"discussion.create",
	"discussion.update",
	"discussion.archive",
	"discussion.post",
	"discussion.answer",
	"discussion.key",
	"discussion.cancel",
	"discussion.stop",
	"discussion.retry",
	"discussion.confirm",
	"discussion.isolate",
	"discussion.interrupt_prev",
	"discussion.permission.decide",
	"discussion.queue.reorder",
	"discussion.member.add",
	"discussion.member.update",
	"discussion.member.remove",
	"discussion.member.restart",
	"discussion.restart_session",
	"discussion.upload.begin",
	"discussion.upload.status",
	"discussion.upload.chunk",
	"discussion.upload.commit",
	"discussion.upload.abort",
	"discussion.attachment.read",
	"discussion.attachment.thumb",
	"discussion.report.read",
	"discussion.summary.clear",
	"discussion.execution.trace",
	"discussion.profile.get",
	"discussion.profile.set",
	"discussion.profile.avatar",
	"bot.avatar",
	"role.avatar",
	"bot.memory.get",
	"bot.memory.set",
	"bot.soul.get",
	"bot.soul.set",
	"role.memory.get",
	"role.memory.set",
	"role.soul.get",
	"role.soul.set",
	"lark.chat.sync.set",
	"bot.chat.list",
	"bot.chat.open",
	"bot.chat.create",
	"bot.chat.workspace",
	"bot.chat.config",
	"bot.chat.reset",
	"role.chat.list",
	"role.chat.open",
	"role.chat.create",
	"role.chat.workspace",
	"role.chat.config",
	"role.chat.reset",
}

var discussionMethodSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(DiscussionMethods))
	for _, name := range DiscussionMethods {
		m[name] = struct{}{}
	}
	return m
}()

// IsDiscussionMethod 判断方法是否属于手机端讨论/机器人/角色/飞书同步白名单。
func IsDiscussionMethod(method string) bool {
	_, ok := discussionMethodSet[method]
	return ok
}

// 可选接口让旧 Host 保持原有能力；device 来自握手，不能由请求冒充。
type discussionHost interface {
	Discussions(context.Context, string, string, json.RawMessage) (any, error)
}

func (c *conn) discussion(id, method string, params json.RawMessage) error {
	h, ok := c.srv.host.(discussionHost)
	if !ok || !c.hasCapability("posse.discussions.v1") {
		return errorf("method_not_found", "Unknown method: %s", method)
	}
	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Minute)
	defer cancel()
	res, err := h.Discussions(ctx, c.deviceID, method, params)
	translateDiscussion(res, c.language())
	c.replyBulk(id, res, err)
	return nil
}

// 原因同时保留原值和显示值，手机仍按原值判断可用的恢复操作。
func translateDiscussion(v any, lang errtext.Lang) {
	switch x := v.(type) {
	case []any:
		for _, child := range x {
			translateDiscussion(child, lang)
		}
	case map[string]any:
		for _, key := range []string{"reason", "paused", "error", "listenError"} {
			if msg, ok := x[key].(string); ok && msg != "" {
				x[key+"Text"] = errtext.MessageIn(lang, msg)
			}
		}
		for _, child := range x {
			translateDiscussion(child, lang)
		}
	}
}
