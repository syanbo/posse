package app

import (
	"context"
	"time"

	"posse/internal/errtext"
	"posse/internal/files"
	"posse/internal/rpc"
)

func (a *app) pollFileChanges(v *filesView) {
	r := a.request()
	v.pollSeq++
	seq := v.pollSeq
	type dirRequest struct {
		path  string
		stamp files.Stamp
		seq   uint64
	}
	type docRequest struct {
		d            *fileDoc
		path         string
		seen, base   files.Stamp
		baseVersion  files.Version
		seq          uint64
		image, dirty bool
	}
	type docResult struct {
		q       docRequest
		stamp   files.Stamp
		content files.Content
		version files.Version
		err     error
	}
	var dirs []dirRequest
	var docs []docRequest
	var paths []string
	if v.dirSeq == nil {
		v.dirSeq = map[string]uint64{}
	}
	if v.tree != nil {
		for _, dir := range v.tree.Visible() {
			v.dirSeq[dir]++
			st, ok := v.tree.Stamp(dir)
			if !ok {
				st = files.Stamp{Missing: true}
			}
			dirs = append(dirs, dirRequest{dir, st, v.dirSeq[dir]})
			paths = append(paths, dir)
		}
	}
	seen := make(map[*fileDocument]bool)
	for _, d := range v.docs {
		if seen[d.fileDocument] {
			continue
		}
		seen[d.fileDocument] = true
		if s := d.save; s != nil && !s.busy && r.bound() {
			r.checkSave(appL(), d, s, nil)
		}
		if d.kind != docLoading && !d.virtual() && d.save == nil && d.loadCancel == nil {
			docs = append(docs, docRequest{d, d.path, d.seen, d.base, d.baseVersion, d.loadSeq, d.kind == docImage || d.kind == docVideo, d.isModified()})
			paths = append(paths, d.path)
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
		defer cancel()
		stats, err := r.fileStats(ctx, paths)
		var dr []rpc.FileDirectoryResult
		var cr []docResult
		var failures []error
		if err == nil {
			var changed []string
			for i, q := range dirs {
				item := stats[i]
				if item.Error != nil {
					failures = append(failures, filePathError(q.path, item.Error))
					continue
				}
				if !item.Stamp.Same(q.stamp) {
					changed = append(changed, q.path)
				}
			}
			if len(changed) > 0 {
				dr, err = r.readDirectories(ctx, changed)
			}
			for i, q := range docs {
				item := stats[len(dirs)+i]
				if item.Error != nil {
					failures = append(failures, filePathError(q.path, item.Error))
					continue
				}
				if item.Stamp.Same(q.seen) {
					continue
				}
				result := docResult{q: q, stamp: item.Stamp}
				if !item.Stamp.Missing && !q.image && !q.dirty {
					result.content, result.version, result.err = r.readFile(ctx, q.path)
					if result.err == nil {
						result.stamp = result.content.Stamp
					}
				}
				cr = append(cr, result)
			}
		}
		a.updateScoped(func() {}, func() {
			if v.pollSeq != seq {
				return
			}
			v.poll.done()
			if !r.current() {
				return
			}
			if current := a.files[v.wsID]; current != nil && current != v {
				return
			}
			globalDirty := false
			dirChanged := false
			if err != nil {
				a.err = errtext.Text(err)
				globalDirty = true
			}
			for _, failure := range failures {
				a.err = errtext.Text(failure)
				globalDirty = true
			}
			for _, item := range dr {
				for _, q := range dirs {
					if q.path == item.Path && v.dirSeq[q.path] == q.seq {
						if a.applyDirectory(v, item) {
							globalDirty = true
						} else {
							dirChanged = true
						}
						break
					}
				}
			}
			for _, item := range cr {
				q, d := item.q, item.q.d
				if d.path != q.path || d.loadSeq != q.seq || !d.base.Same(q.base) || !d.baseVersion.Same(q.baseVersion) {
					continue
				}
				if item.err != nil {
					a.err = errtext.Text(item.err)
					globalDirty = true
					continue
				}
				clean := !d.isModified()
				// 读取时有草稿、回来时已撤销到干净状态：下一轮再取全文，不用空内容重载。
				if q.dirty && clean && !item.stamp.Missing {
					continue
				}
				a.diskChanged(d, item.stamp, item.content, nil)
				if clean && !item.stamp.Missing && !q.image {
					d.baseVersion = item.version
				}
				globalDirty = true
			}
			if globalDirty {
				a.markDirty()
			} else if dirChanged {
				a.markFilesDirty()
			}
			// 无论本轮是否发现变更，只要当前文件视图仍可见就续挂下一拍磁盘轮询，避免依赖全局 markDirty 才续链。
			if v == a.preview {
				if a.selected == previewBoardID && len(v.docs) > 0 && a.windowShown() {
					v.poll.schedule(a.uiContext(), filesPollEvery, a.tickPreviewFiles)
				}
			} else if curW := a.workspace(v.wsID); curW != nil && !curW.Missing && a.selected == v.wsID && a.filesShown(curW) {
				wsID := v.wsID
				v.poll.schedule(a.uiContext(), filesPollEvery, func() { a.tickWorkspaceRepos(wsID) })
			}
		})
	}()
}
