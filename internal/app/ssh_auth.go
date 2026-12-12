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
	mu      sync.Mutex
	queue   []*sshAuthPrompt
	closed  bool
	wake    func()
	onWatch map[uint64]func()
	nextSub uint64
}

func (s *sshAuthentication) subscribe(fn func()) func() {
	s.mu.Lock()
	s.nextSub++
	id := s.nextSub
	if s.onWatch == nil {
		s.onWatch = map[uint64]func(){}
	}
	s.onWatch[id] = fn
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.onWatch, id)
		s.mu.Unlock()
	}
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
	s.mu.Lock()
	var cbs []func()
	for _, fn := range s.onWatch {
		cbs = append(cbs, fn)
	}
	s.mu.Unlock()
	for _, fn := range cbs {
		fn()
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
	c := ui.Current()
	currentPrompt := func() *sshAuthPrompt {
		if s := a.windowOwner().sshAuth; s != nil {
			return s.current()
		}
		return nil
	}
	itemSig := ui.NewSignal(currentPrompt())
	syncItem := func() {
		cur := currentPrompt()
		if itemSig.Peek() != cur {
			itemSig.Set(cur)
		}
	}
	if s := a.windowOwner().sshAuth; s != nil {
		unsub := s.subscribe(func() {
			if c != nil {
				c.Post(syncItem)
			}
		})
		ui.OnCleanup(unsub)
	}
	ui.Watch(func() *sshAuthPrompt {
		a.sigs.track()
		return currentPrompt()
	}, func(cur, _ *sshAuthPrompt) {
		if itemSig.Peek() != cur {
			itemSig.Set(cur)
		}
	})
	// Esc 或遮罩关闭对话框时（itemSig 由 q 变为 nil）结束当前待确认请求，并顺延显示队列中的下一项。
	ui.Watch(itemSig.Get, func(cur, prev *sshAuthPrompt) {
		s := a.windowOwner().sshAuth
		if prev != nil && cur == nil && s != nil && s.current() == prev {
			s.finish(prev, "", context.Canceled)
			prev.value = ""
			if next := s.current(); next != nil {
				itemSig.Set(next)
			}
			a.markDirty()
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
			itemSig.Set(currentPrompt())
			a.markDirty()
		}
		dismiss := func() {
			if s != nil {
				s.finish(q, "", context.Canceled)
			}
			q.value = ""
			itemSig.Set(currentPrompt())
			a.markDirty()
		}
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
				cancel.OnClick(dismiss)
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
