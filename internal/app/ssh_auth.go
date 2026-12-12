package app

import (
	"context"
	"slices"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/remote"
)

type sshAuthResult struct {
	answer string
	err    error
}

type sshAuthPrompt struct {
	ctx    context.Context
	host   string
	prompt remote.Prompt
	cancel context.CancelFunc
	reply  chan sshAuthResult
	value  string // 只由界面线程读写，不进入持久化状态。
}

// SSH 会并发发来提示或提前结束安全密钥通知；队列按请求对象删除，旧取消不影响下一项。
type sshAuthentication struct {
	mu     sync.Mutex
	queue  []*sshAuthPrompt
	closed bool
	wake   func()
}

func (s *sshAuthentication) ask(ctx context.Context, host string, p remote.Prompt, cancel context.CancelFunc) (string, error) {
	q := &sshAuthPrompt{ctx: ctx, host: host, prompt: p, cancel: cancel, reply: make(chan sshAuthResult, 1)}
	s.mu.Lock()
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return "", err
	}
	if s.closed {
		s.mu.Unlock()
		return "", context.Canceled
	}
	s.queue = append(s.queue, q)
	s.mu.Unlock()
	s.changed()
	defer func() {
		s.mu.Lock()
		if i := slices.Index(s.queue, q); i >= 0 {
			s.queue = slices.Delete(s.queue, i, i+1)
		}
		s.mu.Unlock()
		s.changed()
	}()
	select {
	case r := <-q.reply:
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return r.answer, r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (s *sshAuthentication) changed() {
	if s.wake != nil {
		s.wake()
	}
}

func (s *sshAuthentication) current() *sshAuthPrompt {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, q := range s.queue {
		if q.ctx.Err() == nil {
			return q
		}
	}
	return nil
}

func (s *sshAuthentication) finish(q *sshAuthPrompt, answer string, err error) {
	s.mu.Lock()
	i := slices.Index(s.queue, q)
	if i < 0 || q.ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	s.queue = slices.Delete(s.queue, i, i+1)
	s.mu.Unlock()
	// 返回 askpass 失败还可能触发 SSH 的下一次尝试；用户取消要结束整次建连。
	if err != nil && q.cancel != nil {
		q.cancel()
	}
	q.reply <- sshAuthResult{answer, err}
	s.changed()
}

func (s *sshAuthentication) cancelPending(close bool) {
	s.mu.Lock()
	s.closed = s.closed || close
	pending := s.queue
	s.queue = nil
	s.mu.Unlock()
	for _, q := range pending {
		if q.cancel != nil {
			q.cancel()
		}
		q.reply <- sshAuthResult{err: context.Canceled}
	}
	s.changed()
}

func (a *app) sshAuthDialog() {
	currentPrompt := func() *sshAuthPrompt {
		if s := a.windowOwner().sshAuth; s != nil {
			return s.current()
		}
		return nil
	}
	itemSig := ui.NewSignal(currentPrompt())
	ui.Watch(func() *sshAuthPrompt {
		a.sigs.track()
		return currentPrompt()
	}, func(cur, _ *sshAuthPrompt) {
		if itemSig.Peek() != cur {
			itemSig.Set(cur)
		}
	})
	ui.DialogFor(itemSig, func(q *sshAuthPrompt, panel ui.Element) {
		panel.Key(q)
		s := a.windowOwner().sshAuth
		submit := func() {
			answer := q.value
			if q.prompt.Confirm {
				answer = "yes"
			}
			if s != nil {
				s.finish(q, answer, nil)
			}
			q.value = ""
			itemSig.Set(nil)
			a.markDirty()
		}
		ui.Watch(itemSig.Get, func(cur, prev *sshAuthPrompt) {
			if prev == q && cur == nil && s != nil && s.current() == q {
				s.finish(q, "", context.Canceled)
				q.value = ""
				a.markDirty()
			}
		})
		ui.Column().Style(style.Width(sshAuthWidth()), style.Gap(12)).Children(func() {
			titleText(L().SshAuthTitle(q.host), fsTitle)
			ui.Text(q.prompt.Text).Style(style.FontSize(fsBody), style.LineHeight(1.45))
			if !q.prompt.Confirm && !q.prompt.Notify {
				in := fieldInput(&q.value, "").Password(true).OnSubmit(submit)
				in.Element.Label(L().SshAuthAnswer()).AutoFocus()
			}
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
				cancel := confirmButton(pressable(textButton(L().CommonCancel())))
				if q.prompt.Confirm || q.prompt.Notify {
					cancel.AutoFocus()
				}
				cancel.OnClick(func() {
					itemSig.Set(nil)
				})
				if !q.prompt.Notify {
					verb := L().CommonContinue()
					if q.prompt.Confirm {
						verb = L().SshAuthTrust()
					}
					confirmButton(pressable(accentButton(verb))).OnClick(submit)
				}
			})
		})
	})
}
