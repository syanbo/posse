package app

import (
	"context"
	"errors"
	"image"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"posse/internal/errtext"
	"posse/internal/files"
	"posse/internal/media"
	"posse/internal/skills"
	"posse/locales"
)

// 一个技能的文件标签只属于该技能。详情常驻，选中时 path 和 doc 为空。
type skillReaderView struct {
	root, path string
	doc        *fileDoc
	tabs       map[string][]*fileDoc
	scroll     map[string]*ui.ScrollState
	reveal     bool
	stripWidth float32
}

func (r *skillReaderView) tabScroll(dir string) *ui.ScrollState {
	if r.scroll == nil {
		r.scroll = map[string]*ui.ScrollState{}
	}
	s := r.scroll[dir]
	if s == nil {
		s = ui.NewScrollState()
		r.scroll[dir] = s
	}
	return s
}

func (a *app) skillFileActive() bool {
	s := &a.skills
	return a.selected == skillsBoardID && s.page == 0 && !s.issues && a.currentSkill() != nil && s.reader.doc != nil
}

func (r *skillReaderView) close() {
	for _, docs := range r.tabs {
		for _, d := range docs {
			d.releaseView()
		}
	}
	*r = skillReaderView{}
}

func (a *app) selectSkillDetail(sk skills.Skill) {
	s := &a.skills
	s.sel, s.issues = sk.Dir, false
	s.reader.root, s.reader.path, s.reader.doc = sk.Dir, "", nil
	a.markDirty()
}

func (a *app) selectSkillDocument(sk skills.Skill, path string) {
	a.skills.sel, a.skills.issues = sk.Dir, false
	a.readSkillDocument(sk, path)
	a.revealSkillPath(sk, a.skills.reader.path)
	a.markDirty()
}

// 根本身可能经别名访问，树也可能包含指向其它技能目录的软链。
func skillLocalPath(root, path string) (string, error) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", err
	}
	return files.ResolveResourcePath(root, rel)
}

func (a *app) readSkillDocument(sk skills.Skill, path string) {
	if path == sk.File {
		// Codex 可能返回同一目录的另一个入口路径，目录树以真实目录为准。
		path = filepath.Join(sk.Dir, filepath.Base(path))
	}
	// 各入口以实际文件复用标签；断链和越界文件保留原名，由限界读取在标签内提示。
	if resolved, err := skillLocalPath(sk.Dir, path); err == nil {
		path = resolved
	}
	r := &a.skills.reader
	if r.tabs == nil {
		r.tabs = make(map[string][]*fileDoc)
	}
	if r.root == sk.Dir && r.path == path && r.doc != nil {
		return
	}
	r.root, r.path, r.reveal = sk.Dir, path, true
	for _, d := range r.tabs[sk.Dir] {
		if d.path == path {
			r.doc = d
			return
		}
	}
	r.doc = newFileDoc(path)
	r.tabs[sk.Dir] = append(r.tabs[sk.Dir], r.doc)
	a.loadSkillDocument(sk.Dir, r.doc)
}

func (a *app) closeSkillDocument(path string) {
	r := &a.skills.reader
	docs := r.tabs[r.root]
	i := slices.IndexFunc(docs, func(d *fileDoc) bool { return d.path == path })
	if i < 0 {
		return
	}
	docs[i].releaseView()
	docs = slices.Delete(docs, i, i+1)
	r.tabs[r.root] = docs
	if len(docs) == 0 {
		delete(r.tabs, r.root)
	}
	if r.path != path {
		return
	}
	r.path, r.doc = "", nil
	if len(docs) > 0 {
		r.doc = docs[min(i, len(docs)-1)]
		r.path, r.reveal = r.doc.path, true
		a.revealSkillPath(skills.Skill{Dir: r.root}, r.path)
	}
}

func (a *app) rescanSkillDocuments(catalog []skills.Skill) {
	r := &a.skills.reader
	for root, docs := range r.tabs {
		if !slices.ContainsFunc(catalog, func(sk skills.Skill) bool { return sk.Dir == root }) {
			for _, d := range docs {
				d.releaseView()
			}
			delete(r.tabs, root)
			if r.root == root {
				r.root, r.path, r.doc = "", "", nil
			}
			continue
		}
		for _, d := range docs {
			a.loadSkillDocument(root, d)
		}
	}
}

func (a *app) loadSkillDocument(root string, d *fileDoc) {
	d.cancelLoad()
	if d.mdImgs != nil {
		d.mdImgs.close()
		d.mdImgs = nil
	}
	ctx, cancel := context.WithCancel(a.windowContext())
	d.loadCancel = cancel
	seq, path := d.loadSeq, d.path
	skillsWork.Go(func() {
		defer cancel()
		rel, err := filepath.Rel(root, path)
		if err == nil && isVideoPath(path) {
			var st files.Stamp
			var vp *videoPlayer
			resolved, rerr := files.ResolveResourcePath(root, rel)
			if rerr != nil {
				err = rerr
			} else if st, err = files.Stat(resolved); err == nil {
				if st.Missing {
					err = os.ErrNotExist
				} else if st.Mode.IsDir() {
					err = &os.PathError{Op: "open", Path: resolved, Err: syscall.EISDIR}
				} else {
					var info media.VideoInfo
					var first *image.RGBA
					info, first, err = media.ProbeVideo(resolved, videoMaxPixels)
					if err == nil {
						vp = newVideoPlayer(info, first, resolved, "")
					}
				}
			}
			a.update(func() {
				adopted := false
				defer func() {
					if !adopted && vp != nil {
						vp.close()
					}
				}()
				if d.loadSeq != seq {
					return
				}
				d.loadCancel = nil
				closeVideo(d)
				d.base, d.seen, d.deleted = st, st, false
				switch {
				case errors.Is(err, media.ErrUnsupportedVideo):
					d.kind, d.img, d.err, d.errMsg = docError, nil, "", locales.Messages.FilesVideoUnsupported
				case errors.Is(err, syscall.EISDIR):
					d.kind, d.img, d.err, d.errMsg = docError, nil, "", locales.Messages.FilesIsDirectory
				case err != nil:
					d.kind, d.img = docError, nil
					d.err, d.errMsg = readError(err)
				default:
					d.kind, d.video, d.img, d.anim = docVideo, vp, vp.bm, nil
					d.imgInfo = imageInfo{w: vp.info.Size.X, h: vp.info.Size.Y, format: vp.info.Format, bytes: st.Size}
					adopted = true
				}
			})
			return
		}
		if err == nil && isImagePath(path) {
			var st files.Stamp
			var pi media.PreviewImage
			var anim *animPlayer
			resolved, rerr := files.ResolveResourcePath(root, rel)
			if rerr != nil {
				err = rerr
			} else if st, err = files.Stat(resolved); err == nil {
				if st.Missing {
					err = os.ErrNotExist
				} else if st.Mode.IsDir() {
					err = &os.PathError{Op: "open", Path: resolved, Err: syscall.EISDIR}
				} else {
					pi, anim, err = decodeDocImage(resolved)
				}
			}
			a.update(func() {
				if d.loadSeq != seq {
					return
				}
				d.loadCancel = nil
				closeVideo(d)
				d.base, d.seen, d.deleted = st, st, false
				if big, ok := err.(imageTooLarge); ok {
					d.kind, d.img, d.imgInfo = docTooLarge, nil, imageInfo{w: big.w, h: big.h, bytes: st.Size}
					return
				}
				if err != nil {
					d.kind, d.img = docError, nil
					d.err, d.errMsg = readError(err)
					return
				}
				d.kind, d.anim = docImage, anim
				if anim != nil {
					d.img = anim.bm
				} else {
					d.img = ui.NewBitmap(pi.Img)
				}
				d.img.Pixelated()
				d.imgInfo = imageInfo{w: pi.Size.X, h: pi.Size.Y, format: pi.Format, bytes: st.Size, alpha: !pi.Img.Opaque()}
			})
			return
		}
		var content files.Content
		if err == nil {
			var data []byte
			data, content.Stamp, err = skillFileBytes(ctx, root, rel, files.MaxSize)
			switch {
			case content.Stamp.Size > files.MaxSize:
				content.Kind = files.TooLarge
			case files.IsBinary(data):
				content.Kind = files.Binary
			case err == nil:
				content.Text, content.ReadOnly = string(data), true
			}
		}
		a.update(func() {
			if d.loadSeq != seq {
				return
			}
			d.loadCancel = nil
			a.applyContent(d, content, err)
		})
	})
}

// 根内文件和内嵌资源共用项目预览的限界读取。小文件只读一段，超限文件只取首段和大小。
func skillFileBytes(ctx context.Context, root, rel string, limit int64) ([]byte, files.Stamp, error) {
	chunk, err := files.ReadResourceRange(ctx, root, rel, 0, 8<<10, nil)
	if err != nil {
		return nil, files.Stamp{}, err
	}
	st := chunk.Stamp
	if st.Size > limit {
		return nil, st, nil
	}
	if chunk.EOF {
		return chunk.Data, st, nil
	}
	data := make([]byte, len(chunk.Data), st.Size)
	copy(data, chunk.Data)
	for int64(len(data)) < st.Size {
		left := st.Size - int64(len(data))
		chunk, err = files.ReadResourceRange(ctx, root, rel, int64(len(data)), int(min(left, files.RangeLimit)), &st)
		if err != nil {
			return nil, files.Stamp{}, err
		}
		if len(chunk.Data) == 0 {
			return nil, files.Stamp{}, files.ErrChanged
		}
		data = append(data, chunk.Data...)
	}
	return data, st, nil
}

func (r *skillReaderView) modeAction(m locales.Messages) (*ui.SVG, string) {
	d := r.doc
	if d == nil || d.kind != docText || !isMarkdown(d.path) {
		return nil, ""
	}
	if d.preview {
		return iconCode, m.FilesViewSource()
	}
	return iconEye, m.CommonPreview()
}

func (a *app) skillDocumentModeButton() {
	a.skillsReactive(func() {
		r := &a.skills.reader
		if icon, label := r.modeAction(L()); icon != nil {
			iconButton(icon, label).Key("skill-doc-mode").OnClick(func() {
				r.doc.preview = !r.doc.preview
				a.markDirty()
			})
		}
	})
}

func (a *app) skillDocumentView(sk skills.Skill) {
	c := ui.Current()
	if ui.InWindow() && a.sigs.postCtx.Load() == nil {
		a.bindWindowCtx(c)
	}
	type skillDocKey struct {
		mode       string // "source" | "mdpreview" | "other"
		doc        *fileDoc
		path       string
		buf        *editor.Buffer
		skillDir   string
		font       editor.Font
		lineHeight float32
		boldWeight int
		mdSize     float32
		keysVer    int
		theme      *ui.Theme
		locale     string
	}
	ui.DynamicOn(func() skillDocKey {
		a.sigs.track()
		d := a.skills.reader.doc
		if d != nil && d.kind == docText && !d.mdPreview() {
			return skillDocKey{
				mode:       "source",
				doc:        d,
				path:       d.path,
				buf:        d.ed.Buffer,
				font:       a.editorFont(),
				lineHeight: a.state.EditorLineHeight,
				boldWeight: a.editorBoldWeight(),
				keysVer:    a.keysVer,
				theme:      curTheme(),
			}
		}
		if d != nil && d.kind == docText && d.ed.Buffer != nil && d.mdPreview() {
			return skillDocKey{
				mode:     "mdpreview",
				doc:      d,
				path:     d.path,
				buf:      d.ed.Buffer,
				skillDir: sk.Dir,
				mdSize:   a.mdSize(),
				theme:    curTheme(),
				locale:   c.Locale(),
			}
		}
		return skillDocKey{mode: "other"}
	}, func(k skillDocKey) {
		if k.mode == "source" {
			d := k.doc
			f := k.font
			d.ed.Font = editor.Font{Family: f.Family, Size: f.Size, Weight: f.Weight, Italic: f.Italic, Features: f.Features, Antialiased: f.Antialiased}
			d.ed.LineHeight, d.ed.BoldWeight = k.lineHeight, k.boldWeight
			d.ed.Bindings = a.editorBindings()
			d.ed.Theme = editorTheme(k.theme.Dark)
			editor.View(&d.ed).Key("skill-source:"+d.path).Style(style.Grow(1), style.MinWidth(0), style.MinHeight(0))
			return
		}
		if k.mode == "mdpreview" {
			d := k.doc
			scope := ui.Box().Key("skill-file-preview").Style(style.Grow(1), style.MinHeight(0), style.Direction(style.Vertical))
			scope.Children(func() {
				msg := locales.In(k.locale)
				view := mdView{
					theme: k.theme,
					msg:   &msg,
					fileLink: func(target string) func() {
						rel, ok := skillLinkPath(k.skillDir, d.path, target)
						if !ok {
							return nil
						}
						return func() {
							a.openSkillLink(sk, rel)
							a.markDirty()
						}
					},
				}
				a.markdownFileViewWith(d, scope, view, nil, func() *mdImages {
					if d.mdImgs == nil {
						d.mdImgs = newMDImages(filepath.Dir(d.path), k.skillDir)
						d.mdImgs.readLocal = d.mdImgs.readSkillImage
					}
					return d.mdImgs
				})
			})
			return
		}
		ui.Dynamic(func() {
			a.sigs.track()
			if ui.InWindow() {
				wc := ui.Current()
				_ = curTheme()
				_ = reduceMotion(wc)
				_ = wc.Locale()
			}
			a.runPending()
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()
			d := a.skills.reader.doc
			if d == nil {
				return
			}
			m := L()
			var note string
			switch d.kind {
			case docLoading:
				note = m.CommonLoading()
			case docError:
				note = d.errText(m)
			case docTooLarge:
				if d.imgInfo.w > 0 {
					note = m.FilesImageTooLarge(d.imgInfo.w, d.imgInfo.h)
				} else {
					note = m.FilesTooLarge(files.MaxSize >> 20)
				}
			case docBinary:
				note = m.FilesBinaryNoContent()
			case docImage:
				a.imageDocView(d)
				return
			case docVideo:
				a.videoDocView(d)
				return
			}
			if note != "" {
				ui.Text(note).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.Padding(cardPad)).Selectable()
				return
			}
			if d.mdPreview() {
				if d.mdImgs == nil {
					d.mdImgs = newMDImages(filepath.Dir(d.path), sk.Dir)
					d.mdImgs.readLocal = d.mdImgs.readSkillImage
				}
				scope := ui.Box().Key("skill-file-preview").Style(style.Grow(1), style.MinHeight(0), style.Direction(style.Vertical))
				scope.Children(func() {
					view := mdView{imgs: d.mdImgs, fileLink: func(target string) func() {
						rel, ok := skillLinkPath(sk.Dir, d.path, target)
						if !ok {
							return nil
						}
						return func() {
							a.openSkillLink(sk, rel)
							a.markDirty()
						}
					}}
					a.markdownFileView(d, scope, view)
				})
				return
			}
		})
	})
}

func skillLinkPath(root, from, link string) (string, bool) {
	if target, ok := strings.CutPrefix(link, "wiki:"); ok {
		name, _, _ := strings.Cut(target, "#")
		if name == "" {
			return "", false
		}
		if filepath.Ext(name) == "" {
			name += ".md"
		}
		link = (&url.URL{Path: name}).String()
	}
	u, err := url.Parse(link)
	if err != nil || u.IsAbs() || u.Host != "" || u.Path == "" {
		return "", false
	}
	rel, err := skillResourcePath(filepath.Dir(from), root, link)
	return rel, err == nil
}

func skillResourcePath(dir, root, src string) (string, error) {
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return "", errOutsidePreviewRoot
	}
	// 技能在本机，点击或读取图片时能按真实目录校验软链后面的 ..。
	return resourceReferencePath(rel, root, src)
}

func (a *app) openSkillLink(sk skills.Skill, rel string) {
	path, err := files.ResolveResourcePath(sk.Dir, rel)
	if err != nil {
		a.err = errtext.Text(err)
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		a.err = errtext.Text(err)
		return
	}
	if info.IsDir() {
		a.skills.tree.panel = true
		a.revealSkillPath(sk, path)
		a.skills.tree.folder(sk.Dir).SetExpanded(path, true)
		return
	}
	a.selectSkillDocument(sk, path)
}

func (l *mdImages) readSkillImage(src string) ([]byte, string, error) {
	rel, err := skillResourcePath(l.dir, l.root, src)
	if err != nil {
		return nil, "", err
	}
	data, st, err := skillFileBytes(l.ctx, l.root, rel, mdMaxDownload)
	if st.Size > mdMaxDownload {
		return nil, "", errors.New("image too large")
	}
	return data, rel, err
}
