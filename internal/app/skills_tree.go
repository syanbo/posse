package app

import (
	"context"
	"path/filepath"
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/files"
	"posse/internal/skills"
)

// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
type skillFolder struct {
	*files.Tree
	open    bool
	list    ui.ListState
	cursor  string
	reveal  bool
	reading map[string]context.CancelFunc
	errors  map[string]error
}

type skillTreeView struct {
	roots map[string]*skillFolder
	panel bool
}

func (v *skillTreeView) folder(root string) *skillFolder {
	if v.roots == nil {
		v.roots = make(map[string]*skillFolder)
	}
	if v.roots[root] == nil {
		v.roots[root] = &skillFolder{Tree: files.NewTree(root), open: true, reading: make(map[string]context.CancelFunc)}
	}
	return v.roots[root]
}

func (v *skillTreeView) release() {
	for _, f := range v.roots {
		for _, cancel := range f.reading {
			cancel()
		}
	}
	*v = skillTreeView{}
}

func (v *skillTreeView) rescan(catalog []skills.Skill) {
	previous := v.roots
	v.roots = nil
	for _, f := range previous {
		for _, cancel := range f.reading {
			cancel()
		}
	}
	for i := range catalog {
		if old := previous[catalog[i].Dir]; old != nil {
			f := v.folder(old.Root)
			f.open, f.cursor, f.reveal = old.open, old.cursor, old.cursor != ""
			for _, dir := range old.Expansions() {
				f.SetExpanded(dir, true)
			}
		}
	}
}

// 正文内的文件链接和其他页面的技能入口，也要定位到目录树中对应的一行。
func (a *app) revealSkillPath(sk skills.Skill, path string) {
	if path == sk.File {
		path = filepath.Join(sk.Dir, filepath.Base(path))
	}
	if path != sk.Dir && !inDir(path, sk.Dir) {
		return
	}
	f := a.skills.tree.folder(sk.Dir)
	f.open = true
	f.Reveal(path)
	f.cursor, f.reveal = path, true
}

func (a *app) readSkillFolder(f *skillFolder, dir string) {
	if f.Loaded(dir) || f.reading[dir] != nil || f.errors[dir] != nil {
		return
	}
	ctx, cancel := context.WithCancel(a.windowContext())
	f.reading[dir] = cancel
	skillsWork.Go(func() {
		defer cancel()
		rel, err := filepath.Rel(f.Root, dir)
		var entries []files.Entry
		var stamp files.Stamp
		if err == nil {
			entries, stamp, err = files.ReadResourceDir(ctx, f.Root, rel)
		}
		a.update(func() {
			// 重扫或关页后，旧目录结果不能写进新树。
			if a.skills.tree.roots[f.Root] != f {
				return
			}
			delete(f.reading, dir)
			if err != nil {
				if f.errors == nil {
					f.errors = make(map[string]error)
				}
				f.errors[dir] = err
				return
			}
			f.Set(dir, entries, stamp, nil)
		})
	})
}

// skillFilesList 和项目共用文件行，根行也能单独折叠。
func (a *app) skillFilesList(sk skills.Skill, compact bool) {
	f := a.skills.tree.folder(sk.Dir)
	var rows []files.Row
	if f.open {
		for _, dir := range f.Visible() {
			a.readSkillFolder(f, dir)
		}
		rows = f.Rows()
	}
	rowAt := func(i int) files.Row {
		if i == 0 {
			return files.Row{Path: sk.Dir, Name: sk.Name, Dir: true}
		}
		r := rows[i-1]
		r.Depth++
		return r
	}
	current := -1
	if f.cursor == f.Root {
		current = 0
	} else if i := slices.IndexFunc(rows, func(r files.Row) bool { return r.Path == f.cursor }); i >= 0 {
		current = i + 1
	}
	f.list.Key = func(i int) any { return rowAt(i).Path }
	if f.reveal && current >= 0 {
		f.list.ScrollIntoView(current)
		f.reveal = false
	}
	toggleDir := func(path string, open bool) {
		delete(f.errors, path)
		if path == f.Root {
			f.open = open
		} else {
			f.SetExpanded(path, open)
		}
	}
	activate := func(r files.Row) {
		f.cursor, f.reveal = r.Path, false
		if r.Dir {
			toggleDir(r.Path, !(f.open && f.Expanded(r.Path)))
			return
		}
		a.selectSkillDocument(sk, r.Path)
		if compact {
			a.skills.tree.panel = false
		}
	}
	n := 1 + len(rows)
	// TODO(mygo 1.0): ui.List takes the items and a key in 1.0, not a *ListState: ui.List(items, func(it T) K { … }, func(it T, r ui.ListRow) { … }); what ListState held are the list's methods (.Select, .SelectMany, .FollowEnd, .RowHeight…)
	ui.List(&f.list, n, func(i int) {
		r := rowAt(i)
		expanded := r.Dir && f.open && f.Expanded(r.Path)
		selected := a.skills.reader.path == r.Path && a.skills.reader.root == sk.Dir
		if f.list.FocusWithin() && current >= 0 {
			selected = i == current
		}
		row := fileTreeRow(r, expanded, selected, nil)
		if r.Path == sk.Dir {
			label := L().GitExpandPath(r.Name)
			if f.open {
				label = L().GitCollapsePath(r.Name)
			}
			row.Label(label)
		}
		row.OnClick(func() {
			activate(r)
		})
		if expanded {
			if err := f.errors[r.Path]; err != nil {
				usageNote(errtext.Text(err))
			} else if r.Path == sk.Dir && len(rows) == 0 {
				label := L().CommonLoading()
				if f.Loaded(sk.Dir) {
					label = L().FilesEmptyFolder()
				}
				usageNote(label)
			}
		}
	}).Key("skill-files-"+sk.Dir).
		Style(s.Grow(1), s.MinHeight(0)).Focusable().FocusRing(false).Label(L().KeysFileTreeLabel())
	setCursor := func(path string) { f.cursor, f.reveal = path, true }
	switch {
	case f.list.Shortcut(0, ui.KeyDown):
		setCursor(rowAt(min(current+1, n-1)).Path)
	case f.list.Shortcut(0, ui.KeyUp):
		setCursor(rowAt(max(current-1, 0)).Path)
	case current < 0:
		return
	case f.list.Shortcut(0, ui.KeyRight):
		r := rowAt(current)
		if r.Dir && !(f.open && f.Expanded(r.Path)) {
			toggleDir(r.Path, true)
		} else if current+1 < n && rowAt(current+1).Depth > r.Depth {
			setCursor(rowAt(current + 1).Path)
		}
	case f.list.Shortcut(0, ui.KeyLeft):
		r := rowAt(current)
		if r.Dir && f.open && f.Expanded(r.Path) {
			toggleDir(r.Path, false)
		} else if r.Path != sk.Dir {
			setCursor(filepath.Dir(r.Path))
		}
	case f.list.Shortcut(0, ui.KeyEnter):
		activate(rowAt(current))
	}
}
