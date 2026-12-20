package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/egoist/mygo/ui/editor"

	"posse/internal/errtext"
	"posse/internal/files"
	"posse/internal/rpc"
	"posse/locales"
)

const autoSaveDefaultIdleSec = 3

var autoSaveIdleOptions = []int{1, 3, 5, 15}

// 一份提交从检查到结果核对始终绑定原文档及快照；后来的编辑不改变这份提交。
type fileSave struct {
	path     string
	buffer   *editor.Buffer
	snapshot editor.Snapshot
	seq      uint64
	expected files.Version
	hash     string
	ref      *rpc.DesktopOperationRef
	busy     bool
	waiters  []func(bool)
}

func (s *fileSave) matches(d *fileDoc) bool {
	return d.path == s.path && d.ed.Buffer == s.buffer && d.loadSeq == s.seq
}

func saveDone(done func(bool), ok bool) {
	if done != nil {
		done(ok)
	}
}

func finishSave(s *fileSave, done func(bool), ok bool) {
	saveDone(done, ok)
	if s != nil && len(s.waiters) > 0 {
		waiters := s.waiters
		s.waiters = nil
		for _, w := range waiters {
			saveDone(w, ok)
		}
	}
}

func (a *app) autoSaveEnabled() bool {
	return a != nil && a.state.AutoSave
}

func (a *app) autoSaveBlurEnabled() bool {
	return a.autoSaveEnabled() && !a.state.AutoSaveBlurOff
}

func (a *app) autoSaveIdleEnabled() bool {
	return a.autoSaveEnabled() && !a.state.AutoSaveIdleOff
}

func (a *app) autoSaveIdleSeconds() int {
	if a != nil && slices.Contains(autoSaveIdleOptions, a.state.AutoSaveIdleSec) {
		return a.state.AutoSaveIdleSec
	}
	return autoSaveDefaultIdleSec
}

func (a *app) autoSaveIdleDelay() time.Duration {
	if a != nil && a.autoSaveDelayOverride > 0 {
		return a.autoSaveDelayOverride
	}
	return time.Duration(a.autoSaveIdleSeconds()) * time.Second
}

func (d *fileDocument) cancelAutoSave() {
	if d == nil {
		return
	}
	d.autoSaveSeq++
	if d.autoSaveTimer != nil {
		d.autoSaveTimer.Stop()
		d.autoSaveTimer = nil
	}
}

func (a *app) hasOpenDoc(target *fileDocument) bool {
	if a == nil || target == nil {
		return false
	}
	check := func(v *filesView) bool {
		if v == nil {
			return false
		}
		for _, d := range v.docs {
			if d.fileDocument == target {
				return true
			}
		}
		return false
	}
	if check(a.preview) {
		return true
	}
	for _, v := range a.files {
		if check(v) {
			return true
		}
	}
	return false
}

// scheduleAutoSave 为已修改的文本文件重置停止编辑后的自动保存防抖计时器。
func (a *app) scheduleAutoSave(d *fileDoc) {
	if a == nil || d == nil || d.fileDocument == nil || !a.autoSaveIdleEnabled() {
		return
	}
	if d.kind != docText || d.ed.Buffer == nil || d.virtual() || d.readOnly || d.conflict || d.deleted {
		return
	}
	if !d.isModified() {
		d.cancelAutoSave()
		return
	}
	if !a.request().saveAllowed() {
		return
	}
	d.cancelAutoSave()
	seq := d.autoSaveSeq
	doc := d
	r := a.request()
	delay := a.autoSaveIdleDelay()
	d.autoSaveTimer = time.AfterFunc(delay, func() {
		a.update(func() {
			if doc.autoSaveSeq != seq {
				return
			}
			doc.autoSaveTimer = nil
			if !a.autoSaveIdleEnabled() || !r.current() || !a.hasOpenDoc(doc.fileDocument) {
				return
			}
			r.autoSaveDoc(appL(), doc, nil)
		})
	})
}

// syncAutoSaveTimers 在自动保存设置变更后同步各主机已打开文档的空闲计时器。
func (a *app) syncAutoSaveTimers() {
	owner := a.windowOwner()
	if owner == nil {
		return
	}
	syncHost := func(h *app) {
		if h == nil {
			return
		}
		seen := make(map[*fileDocument]bool)
		visit := func(v *filesView) {
			if v == nil {
				return
			}
			for _, d := range v.docs {
				if d == nil || d.fileDocument == nil || seen[d.fileDocument] {
					continue
				}
				seen[d.fileDocument] = true
				if !h.autoSaveIdleEnabled() {
					d.cancelAutoSave()
				} else if d.save == nil && d.isModified() {
					h.scheduleAutoSave(d)
				}
			}
		}
		visit(h.preview)
		for _, v := range h.files {
			visit(v)
		}
	}
	if owner.views != nil {
		for _, id := range owner.views.order {
			syncHost(owner.views.all[id])
		}
		return
	}
	syncHost(owner)
}

func (a *app) autoSaveDocOnBlur(d *fileDoc) {
	if a == nil || d == nil || d.fileDocument == nil || !a.autoSaveBlurEnabled() {
		return
	}
	if !a.hasOpenDoc(d.fileDocument) {
		return
	}
	a.request().autoSaveDoc(appL(), d, nil)
}

func (a *app) autoSaveDirtyOnBlur() {
	if a == nil || !a.autoSaveBlurEnabled() {
		return
	}
	r := a.request()
	m := appL()
	for _, d := range a.dirtyDocs() {
		r.autoSaveDoc(m, d, nil)
	}
}

func (a *app) autoSaveOnBlur() {
	owner := a.windowOwner()
	if owner == nil || !owner.autoSaveBlurEnabled() {
		return
	}
	if owner.views != nil {
		for _, id := range owner.views.order {
			if h := owner.views.all[id]; h != nil {
				h.autoSaveDirtyOnBlur()
			}
		}
		return
	}
	owner.autoSaveDirtyOnBlur()
}

// autoSaveDocs 静默尝试保存一批文档（可跨主机），全部结束（成功或跳过/冲突）后回调 done。
func (a *app) autoSaveDocs(docs []*fileDoc, done func()) {
	seen := make(map[*fileDocument]bool, len(docs))
	var list []*fileDoc
	for _, d := range docs {
		if d == nil || d.fileDocument == nil || seen[d.fileDocument] {
			continue
		}
		seen[d.fileDocument] = true
		list = append(list, d)
	}
	if len(list) == 0 {
		if done != nil {
			done()
		}
		return
	}
	remaining := len(list)
	stepDone := func(bool) {
		remaining--
		if remaining == 0 && done != nil {
			done()
		}
	}
	m := appL()
	for _, d := range list {
		owner := a.documentOwner(d)
		if owner == nil {
			stepDone(false)
			continue
		}
		owner.request().autoSaveDoc(m, d, stepDone)
	}
}

func (a *app) saveDoc(m locales.Messages, d *fileDoc, done func(bool)) {
	a.request().saveDoc(m, d, done)
}

func (r appRequest) saveAllowed() bool {
	return r.bound() && (r.host == nil || r.snapshot.Controlled) &&
		(r.client == nil || !r.client.Remote || r.client.Desktop != nil)
}

func (r appRequest) saveError(m locales.Messages, d *fileDoc, err error) {
	if r.bound() {
		r.app.err = m.FilesSaveFailed(d.name(m), errtext.Text(err))
	}
}

func (r appRequest) saveVersion(ctx context.Context, path string) (files.Version, error) {
	if !r.bound() {
		return files.Version{}, context.Canceled
	}
	if r.client != nil && r.client.Desktop != nil {
		return r.client.FileVersion(ctx, path)
	}
	if r.client != nil && r.client.Remote {
		return files.Version{}, rpc.Errorf(rpc.CodeReadOnly, "desktop identity required for file saves")
	}
	return files.ReadVersion(ctx, path)
}

func (r appRequest) saveDoc(m locales.Messages, d *fileDoc, done func(bool)) {
	r.saveDocWithMode(m, d, false, done)
}

func (r appRequest) autoSaveDoc(m locales.Messages, d *fileDoc, done func(bool)) {
	r.saveDocWithMode(m, d, true, done)
}

func (r appRequest) saveDocWithMode(m locales.Messages, d *fileDoc, auto bool, done func(bool)) {
	if !r.bound() || d == nil || d.kind != docText || d.ed.Buffer == nil {
		if !auto && d != nil {
			r.saveError(m, d, rpc.Errorf(rpc.CodeReadOnly, "desktop control is no longer held"))
		}
		saveDone(done, false)
		return
	}
	if auto && d.virtual() {
		saveDone(done, false)
		return
	}
	d.syncEditorFromLive()
	if s := d.save; s != nil {
		if auto {
			if s.busy {
				// 正在保存时合并等待回调，避免关闭标签/窗口因并发保存误弹确认框。
				if done != nil {
					s.waiters = append(s.waiters, done)
				}
				return
			}
			saveDone(done, false)
			return
		}
		if s.busy {
			r.saveError(m, d, errors.New("file save is still running"))
			saveDone(done, false)
		} else {
			r.checkSave(m, d, s, done)
		}
		return
	}
	if auto {
		if !d.isModified() {
			d.cancelAutoSave()
			saveDone(done, true)
			return
		}
		if !r.saveAllowed() || d.readOnly || d.conflict || d.deleted {
			saveDone(done, false)
			return
		}
	} else if !r.saveAllowed() || d.readOnly {
		r.saveError(m, d, rpc.Errorf(rpc.CodeReadOnly, "desktop control is no longer held"))
		saveDone(done, false)
		return
	}
	d.cancelAutoSave()
	d.cancelLoad()
	s := &fileSave{path: d.path, buffer: d.ed.Buffer, snapshot: d.ed.Buffer.Snapshot(), seq: d.loadSeq, expected: d.baseVersion, busy: true}
	d.save, d.transient = s, false
	base := d.base
	go func() {
		ctx, cancel := context.WithTimeout(r.app.windowContext(), 30*time.Second)
		defer cancel()
		version, err := r.saveVersion(ctx, s.path)
		r.app.update(func() {
			if d.save != s || !s.matches(d) || !r.saveAllowed() {
				if d.save == s {
					d.save = nil
				}
				finishSave(s, done, false)
				return
			}
			if err != nil {
				d.save = nil
				if !auto {
					r.saveError(m, d, err)
				}
				finishSave(s, done, false)
				return
			}
			same := s.expected.Same(version)
			if s.expected.Path == "" {
				// 旧窗口文档及明确迁移路径的文档仍有磁盘戳；保留已有摘要的额外约束。
				same = base.Same(version.Stamp) && base.Mode == version.Stamp.Mode && (s.expected.Hash == "" || s.expected.Hash == version.Hash)
			}
			s.expected = version
			if !same {
				d.save = nil
				if auto {
					if version.Stamp.Missing && !base.Missing {
						d.deleted = true
					} else {
						d.conflict = true
					}
					finishSave(s, done, false)
					return
				}
				d.conflict = true
				finishSave(s, nil, false)
				r.confirmSave(m, d, s, done)
				return
			}
			r.writeSave(m, d, s, auto, done)
		})
	}()
}

func (r appRequest) confirmSave(m locales.Messages, d *fileDoc, s *fileSave, done func(bool)) {
	shown := r.app.displayed()
	decided := false
	seq := shown.confirmSeq + 1
	shown.confirm(m.FilesOverwriteConfirm(), m.FilesOverwriteBody(d.name(m)), m.FilesSaveAnyway(), func() {
		r.app.update(func() {
			if decided {
				return
			}
			decided = true
			if shown.confirmSeq != seq {
				saveDone(done, false)
				return
			}
			shown.confirmCancel = nil
			if !r.saveAllowed() || !s.matches(d) || d.save != nil {
				saveDone(done, false)
				return
			}
			d.save, s.busy = s, true
			r.writeSave(m, d, s, false, done)
		})
	})
	shown.confirmCancel = func() {
		if !decided {
			decided = true
			saveDone(done, false)
		}
	}
}

// 未建立主机会话的测试保留直接写路径，同样使用完整版本的条件替换。
// 生产窗口只经目标执行器保存，不回退到直接写盘。
func (r appRequest) writeSave(m locales.Messages, d *fileDoc, s *fileSave, auto bool, done func(bool)) {
	go func() {
		ctx, cancel := context.WithTimeout(r.app.windowContext(), 30*time.Second)
		defer cancel()
		var out rpc.FileSaveResult
		var err error
		var hash string
		if !r.saveAllowed() {
			err = context.Canceled
		} else if r.client != nil && r.client.Desktop != nil {
			var body saveBuffer
			_, err = s.snapshot.WriteTo(&body)
			if err == nil {
				sum := sha256.Sum256(body.Bytes())
				hash = hex.EncodeToString(sum[:])
				out, err = r.client.SaveFile(ctx, rpc.FileSaveParams{Path: s.path, Expected: s.expected, Data: body.Bytes(), Hash: hash, Revision: s.snapshot.Version()})
			}
		} else {
			out.Version, err = files.WriteFileCoordinated(ctx, s.path, s.expected, func(w io.Writer) error {
				_, err := s.snapshot.WriteTo(w)
				return err
			})
			out.Revision = s.snapshot.Version()
			hash = out.Version.Hash
		}
		r.app.update(func() {
			if d.save != s {
				finishSave(s, done, false)
				return
			}
			s.busy, s.hash = false, hash
			var re *rpc.Error
			unknown := errors.As(err, &re) && re.Code == rpc.CodeOutcomeUnknown
			if unknown {
				var ref rpc.DesktopOperationRef
				if json.Unmarshal(re.Data, &ref) == nil && ref.Sequence != 0 {
					s.ref = &ref
				}
			} else if err != nil {
				d.save = nil
				if errors.Is(err, files.ErrSaveConflict) || errors.As(err, &re) && re.Code == rpc.CodeConflict {
					d.conflict = true
				}
			} else if out.Revision != s.snapshot.Version() || out.Version.Hash != hash || out.Version.Stamp.Missing || out.Version.Path == "" {
				err = errors.New("invalid file save response; inspect the file before saving again")
			} else if r.bound() && s.matches(d) {
				d.savedSnapshot(s, out.Version)
			}
			if err != nil && !auto {
				r.saveError(m, d, err)
			}
			stillMod := r.bound() && d.save == nil && d.isModified()
			if err == nil && stillMod && r.app.autoSaveIdleEnabled() {
				r.app.scheduleAutoSave(d)
			}
			finishSave(s, done, err == nil && r.bound() && d.save == nil && !d.isModified())
		})
	}()
}

func (d *fileDoc) savedSnapshot(s *fileSave, version files.Version) {
	s.buffer.MarkSnapshotSaved(s.snapshot)
	d.save, d.baseVersion = nil, version
	d.base, d.seen = version.Stamp, version.Stamp
	d.conflict, d.deleted, d.modStale = false, false, true
	d.reportedMod = d.isModified()
}

// 未知结果只能先核对。即使内容不同，也结束本次保存动作；再次覆盖须重新发起并确认。
func (r appRequest) checkSave(m locales.Messages, d *fileDoc, s *fileSave, done func(bool)) {
	s.busy = true
	path := d.path
	go func() {
		ctx, cancel := context.WithTimeout(r.app.windowContext(), 30*time.Second)
		defer cancel()
		var version files.Version
		var err error
		pending := false
		if s.ref != nil && r.client != nil {
			check, checkErr := r.client.CheckFileSave(ctx, *s.ref, path, s.hash)
			version, pending, err = check.Version, check.Pending, checkErr
		} else {
			version, err = r.saveVersion(ctx, path)
		}
		r.app.update(func() {
			if d.save != s {
				saveDone(done, false)
				return
			}
			s.busy = false
			if !r.bound() || d.path != path {
				saveDone(done, false)
				return
			}
			if pending {
				err = errors.New("file save is still running")
			}
			if err != nil {
				if version.Path != "" && !pending {
					d.save = nil
					d.conflict = true
				}
				r.saveError(m, d, err)
				saveDone(done, false)
				return
			}
			if s.matches(d) && !version.Stamp.Missing && s.hash != "" && version.Hash == s.hash {
				d.savedSnapshot(s, version)
				saveDone(done, !d.isModified())
				return
			}
			d.save = nil
			d.conflict = true
			r.saveError(m, d, errors.New("saved content could not be confirmed; inspect the file before saving again"))
			saveDone(done, false)
		})
	}()
}

type saveBuffer struct{ body bytes.Buffer }

func (b *saveBuffer) Bytes() []byte { return b.body.Bytes() }

func (b *saveBuffer) Write(p []byte) (int, error) {
	if len(p) > files.MaxSize-b.body.Len() {
		return 0, fmt.Errorf("file exceeds the maximum size of %d bytes", files.MaxSize)
	}
	return b.body.Write(p)
}
