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
	s := a.windowOwner().sshAuth
	if s == nil {
		return
	}
	q := s.current()
	if q == nil {
		return
	}
	open := true
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&open, func() {
		ui.Column().Style(style.Width(sshAuthWidth()), style.Gap(12)).Children(func() {
			titleText(L().SshAuthTitle(q.host), fsTitle)
			ui.Text(q.prompt.Text).Style(style.FontSize(fsBody), style.LineHeight(1.45))
			var submitted bool
			if !q.prompt.Confirm && !q.prompt.Notify {
				// TODO(mygo 1.0): Submitted() is gone: run the code in .OnSubmit(func() { … })
				submitted = fieldInput(&q.value, "").Password(true).Label(L().SshAuthAnswer()).AutoFocus().Submitted()
			}
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
				cancel := confirmButton(pressable(textButton(L().CommonCancel())))
				if q.prompt.Confirm || q.prompt.Notify {
					cancel.AutoFocus()
				}
				// TODO(mygo 1.0): this handler changes open, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				cancel.OnClick(func() {
					open = false
				})
				if !q.prompt.Notify {
					verb := L().CommonContinue()
					if q.prompt.Confirm {
						verb = L().SshAuthTrust()
					}
					// TODO(mygo 1.0): this handler changes submitted, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					confirmButton(pressable(accentButton(verb))).OnClick(func() {
						submitted = true
					})
				}
			})
			if open && submitted {
				answer := q.value
				if q.prompt.Confirm {
					answer = "yes"
				}
				s.finish(q, answer, nil)
				q.value = ""
			}
		})
	}).Key(q)

	if !open {
		s.finish(q, "", context.Canceled)
		q.value = ""
	}
}
