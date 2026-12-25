package app

import (
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
)

// pasteAndSubmitTermView 通过已接入的 termView 粘贴文本并按目标 Agent 统一策略延迟回车提交。
// focusFn 在粘贴后立即拉回焦点；canEnter 在延迟到期前复核目标视图、运行代次与等待审批守卫。
func (a *app) pasteAndSubmitTermView(tv *termView, agentName, text string, intent agent.SendIntent, send bool, focusFn func(), canEnter func() bool) {
	if tv == nil || tv.term == nil || text == "" {
		return
	}
	tv.term.Paste(text)
	if focusFn != nil {
		focusFn()
	}
	if !send {
		return
	}
	if !ui.InWindow() {
		tv.term.Send([]byte("\r"))
		return
	}
	delay := agent.SendPolicyFor(agentName).EnterDelayFor(text, intent)
	afterUI(delay, func() {
		if canEnter == nil || canEnter() {
			tv.term.Send([]byte("\r"))
		}
	})
}
