package mobile

import (
	"posse/internal/history"
	"posse/internal/nativechat"
)

// drafter 复用 internal/nativechat.Drafter，保持移动端现有调用与测试零改动。
type drafter = nativechat.Drafter

func newDrafter(agent string) *drafter { return nativechat.NewDrafter(agent) }

func draftNorm(s string) string { return nativechat.DraftNorm(s) }

func antigravityDraftNorm(text string, screen bool) string {
	return nativechat.AntigravityDraftNorm(text, screen)
}

func draftNote(d *drafter, msgs []history.ChatMessage) { d.Note(msgs) }
