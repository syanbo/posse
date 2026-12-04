package app

import (
	"cmp"
	"encoding/json"
	"html"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"posse/locales"
)

const (
	webHistoryFileName     = "web-history.json"
	webHistoryFileVersion  = 1
	webHistoryMaxUnstarred = 500
	webHistoryStatTTL      = 3 * time.Second
	webHistoryTitleScanMax = 16 * 1024
	webHistoryTitleMaxRune = 160

	webHistoryKindWeb  = "web"
	webHistoryKindHTML = "html"

	webHistoryOpenWeb     = "web"
	webHistoryOpenPreview = "preview"

	webFilterAll  = 0
	webFilterWeb  = 1
	webFilterHTML = 2
)

// webHistoryEntry 是用户访问过的网页或本地 HTML 历史条目。
type webHistoryEntry struct {
	Key       string    `json:"key"`
	Kind      string    `json:"kind"`
	OpenMode  string    `json:"openMode,omitempty"`
	URL       string    `json:"url"`
	Path      string    `json:"path,omitempty"`
	Title     string    `json:"title,omitempty"`
	Project   string    `json:"project,omitempty"`
	Starred   bool      `json:"starred,omitempty"`
	VisitedAt time.Time `json:"visitedAt"`
	Visits    int       `json:"visits,omitempty"`
}

type webHistoryFile struct {
	Version int               `json:"version"`
	Entries []webHistoryEntry `json:"entries,omitempty"`
}

type webHistoryStat struct {
	missing bool
	checked time.Time
}

// webHistoryStore 维护窗口共享的网页与本地 HTML 访问历史，落盘到 $POSSE_HOME/web-history.json。
type webHistoryStore struct {
	loaded  bool
	home    string
	entries []webHistoryEntry
	stats   map[string]webHistoryStat
}

var (
	webHistSaveSeq atomic.Uint64
	webHistSave    struct {
		sync.Mutex
		written map[string]uint64
	}
)

func webHistoryPath(home string) string { return filepath.Join(home, webHistoryFileName) }

func (a *app) webHistory() *webHistoryStore {
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	st := &owner.webHist
	if !st.loaded || st.home != owner.home {
		st.loaded = true
		st.home = owner.home
		st.entries = loadWebHistoryEntries(owner.home)
		st.stats = nil
	}
	return st
}

func loadWebHistoryEntries(home string) []webHistoryEntry {
	if home == "" {
		return nil
	}
	b, err := os.ReadFile(webHistoryPath(home))
	if err != nil {
		return nil
	}
	var f webHistoryFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil
	}
	seen := make(map[string]int, len(f.Entries))
	out := make([]webHistoryEntry, 0, len(f.Entries))
	for _, e := range f.Entries {
		e = normalizeWebHistoryEntry(e)
		if e.Key == "" {
			continue
		}
		if idx, ok := seen[e.Key]; ok {
			out[idx] = mergeWebHistoryEntry(out[idx], e)
			continue
		}
		seen[e.Key] = len(out)
		out = append(out, e)
	}
	sortAndTrimWebHistory(&out)
	return out
}

func normalizeWebHistoryEntry(e webHistoryEntry) webHistoryEntry {
	if e.Path != "" {
		clean := filepath.Clean(e.Path)
		if !filepath.IsAbs(clean) {
			return webHistoryEntry{}
		}
		e.Path = clean
		e.URL = fileURL(clean)
		e.Key = "file:" + clean
		if e.Kind == "" {
			if isHTML(clean) {
				e.Kind = webHistoryKindHTML
			} else {
				e.Kind = webHistoryKindWeb
			}
		}
		if e.OpenMode != webHistoryOpenWeb && e.OpenMode != webHistoryOpenPreview {
			if e.Kind == webHistoryKindHTML {
				e.OpenMode = webHistoryOpenPreview
			} else {
				e.OpenMode = webHistoryOpenWeb
			}
		}
	} else {
		key, kind, cleanURL, localPath, ok := webHistoryTargetForURL(e.URL)
		if !ok {
			return webHistoryEntry{}
		}
		e.Key = key
		e.URL = cleanURL
		e.Path = localPath
		e.Kind = kind
		if e.OpenMode != webHistoryOpenWeb && e.OpenMode != webHistoryOpenPreview {
			e.OpenMode = webHistoryOpenWeb
		}
	}
	e.Title = trimWebHistoryTitle(e.Title)
	e.Project = strings.TrimSpace(e.Project)
	if e.Visits <= 0 {
		e.Visits = 1
	}
	return e
}

func mergeWebHistoryEntry(a, b webHistoryEntry) webHistoryEntry {
	if b.VisitedAt.After(a.VisitedAt) {
		a.VisitedAt = b.VisitedAt
		if b.Title != "" {
			a.Title = b.Title
		}
		if b.Project != "" {
			a.Project = b.Project
		}
		if b.OpenMode != "" {
			a.OpenMode = b.OpenMode
		}
	} else {
		if a.Title == "" {
			a.Title = b.Title
		}
		if a.Project == "" {
			a.Project = b.Project
		}
	}
	a.Starred = a.Starred || b.Starred
	a.Visits += b.Visits
	return a
}

func sortAndTrimWebHistory(entries *[]webHistoryEntry) {
	list := *entries
	slices.SortStableFunc(list, func(a, b webHistoryEntry) int {
		if !a.VisitedAt.Equal(b.VisitedAt) {
			if a.VisitedAt.After(b.VisitedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Key, b.Key)
	})
	unstarred := 0
	out := list[:0]
	for _, e := range list {
		if e.Starred {
			out = append(out, e)
			continue
		}
		if unstarred >= webHistoryMaxUnstarred {
			continue
		}
		unstarred++
		out = append(out, e)
	}
	*entries = out
}

func (a *app) saveWebHistory() {
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	if owner.home == "" {
		return
	}
	home := owner.home
	entries := slices.Clone(owner.webHist.entries)
	seq := webHistSaveSeq.Add(1)
	uiSaveWG.Add(1)
	go func() {
		defer uiSaveWG.Done()
		_ = saveWebHistorySeq(home, entries, seq)
	}()
}

func saveWebHistorySeq(home string, entries []webHistoryEntry, seq uint64) error {
	b, err := json.Marshal(webHistoryFile{
		Version: webHistoryFileVersion,
		Entries: entries,
	})
	if err != nil {
		return err
	}
	webHistSave.Lock()
	defer webHistSave.Unlock()
	path := webHistoryPath(home)
	if seq < webHistSave.written[path] {
		return nil
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if webHistSave.written == nil {
		webHistSave.written = make(map[string]uint64)
	}
	webHistSave.written[path] = seq
	return nil
}

// webHistoryTargetForURL 规范化网页标签网址并返回去重键与类型。
func webHistoryTargetForURL(raw string) (key, kind, cleanURL, localPath string, ok bool) {
	link := persistableWebURL(raw)
	if link == "" {
		return "", "", "", "", false
	}
	u, err := url.Parse(link)
	if err != nil {
		return "", "", "", "", false
	}
	if strings.EqualFold(u.Scheme, "file") {
		clean := filepath.Clean(u.Path)
		if !filepath.IsAbs(clean) {
			return "", "", "", "", false
		}
		kind = webHistoryKindWeb
		if isHTML(clean) {
			kind = webHistoryKindHTML
		}
		return "file:" + clean, kind, fileURL(clean), clean, true
	}
	return link, webHistoryKindWeb, link, "", true
}

// webHistoryTargetForLocalHTML 规范化本地 HTML 文件路径并返回去重键。
func webHistoryTargetForLocalHTML(path string) (key, cleanURL, cleanPath string, ok bool) {
	if path == "" {
		return "", "", "", false
	}
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) || !isHTML(clean) {
		return "", "", "", false
	}
	return "file:" + clean, fileURL(clean), clean, true
}

func trimWebHistoryTitle(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	r := []rune(s)
	if len(r) > webHistoryTitleMaxRune {
		return string(r[:webHistoryTitleMaxRune])
	}
	return s
}

// extractHTMLTitle 从 HTML 源码前部轻量提取 <title> 内容，用于提升本地 HTML 历史辨识度。
func extractHTMLTitle(src string) string {
	if len(src) > webHistoryTitleScanMax {
		src = src[:webHistoryTitleScanMax]
	}
	lower := strings.ToLower(src)
	pos := 0
	for {
		idx := strings.Index(lower[pos:], "<title")
		if idx < 0 {
			return ""
		}
		start := pos + idx + len("<title")
		if start < len(lower) {
			ch := lower[start]
			if ch != '>' && ch != ' ' && ch != '\t' && ch != '\n' && ch != '\r' && ch != '/' {
				pos = start
				continue
			}
		}
		gt := strings.IndexByte(lower[start:], '>')
		if gt < 0 {
			return ""
		}
		contentStart := start + gt + 1
		end := strings.Index(lower[contentStart:], "</title")
		if end < 0 {
			return ""
		}
		raw := src[contentStart : contentStart+end]
		return trimWebHistoryTitle(html.UnescapeString(raw))
	}
}

func (a *app) webHistoryProjectName(w *workspace) string {
	if w == nil || w.ID == "" || w.ID == chatVirtualID || w.ID == previewBoardID {
		return ""
	}
	if p := a.projectOf(w); p != nil && strings.TrimSpace(p.Name) != "" {
		return strings.TrimSpace(p.Name)
	}
	return strings.TrimSpace(w.Name)
}

func (a *app) workspaceForWebDoc(wd *webDoc) *workspace {
	if wd == nil {
		return nil
	}
	for wsID, v := range a.files {
		for _, d := range v.docs {
			if d.web == wd {
				return a.workspace(wsID)
			}
		}
	}
	return nil
}

func (a *app) workspaceForFileDoc(d *fileDoc) *workspace {
	if d == nil {
		return nil
	}
	for wsID, v := range a.files {
		for _, x := range v.docs {
			if x == d {
				return a.workspace(wsID)
			}
		}
	}
	return nil
}

func (a *app) recordWebHistoryVisit(rawURL, title string, w *workspace) {
	key, kind, cleanURL, localPath, ok := webHistoryTargetForURL(rawURL)
	if !ok {
		return
	}
	a.upsertWebHistory(webHistoryEntry{
		Key:       key,
		Kind:      kind,
		OpenMode:  webHistoryOpenWeb,
		URL:       cleanURL,
		Path:      localPath,
		Title:     trimWebHistoryTitle(title),
		Project:   a.webHistoryProjectName(w),
		VisitedAt: time.Now(),
		Visits:    1,
	}, true)
}

func (a *app) updateWebHistoryTitle(rawURL, title string, w *workspace) {
	title = trimWebHistoryTitle(title)
	if title == "" {
		return
	}
	key, kind, cleanURL, localPath, ok := webHistoryTargetForURL(rawURL)
	if !ok {
		return
	}
	st := a.webHistory()
	for i := range st.entries {
		if st.entries[i].Key == key {
			if st.entries[i].Title == title {
				return
			}
			st.entries[i].Title = title
			a.saveWebHistory()
			return
		}
	}
	a.upsertWebHistory(webHistoryEntry{
		Key:       key,
		Kind:      kind,
		OpenMode:  webHistoryOpenWeb,
		URL:       cleanURL,
		Path:      localPath,
		Title:     title,
		Project:   a.webHistoryProjectName(w),
		VisitedAt: time.Now(),
		Visits:    1,
	}, true)
}

func (a *app) recordLocalHTMLHistoryVisit(path, title string, w *workspace) {
	if a.remoteHost() {
		return
	}
	key, cleanURL, cleanPath, ok := webHistoryTargetForLocalHTML(path)
	if !ok {
		return
	}
	a.upsertWebHistory(webHistoryEntry{
		Key:       key,
		Kind:      webHistoryKindHTML,
		OpenMode:  webHistoryOpenPreview,
		URL:       cleanURL,
		Path:      cleanPath,
		Title:     trimWebHistoryTitle(title),
		Project:   a.webHistoryProjectName(w),
		VisitedAt: time.Now(),
		Visits:    1,
	}, true)
}

func (a *app) updateLocalHTMLHistoryTitle(path, title string) {
	if a.remoteHost() {
		return
	}
	title = trimWebHistoryTitle(title)
	if title == "" {
		return
	}
	key, _, _, ok := webHistoryTargetForLocalHTML(path)
	if !ok {
		return
	}
	st := a.webHistory()
	for i := range st.entries {
		if st.entries[i].Key == key {
			if st.entries[i].Title == title {
				return
			}
			st.entries[i].Title = title
			a.saveWebHistory()
			return
		}
	}
}

func (a *app) upsertWebHistory(entry webHistoryEntry, bumpVisit bool) {
	st := a.webHistory()
	if entry.VisitedAt.IsZero() {
		entry.VisitedAt = time.Now()
	}
	if entry.Path != "" && st.stats != nil {
		delete(st.stats, entry.Path)
	}
	for i := range st.entries {
		if st.entries[i].Key != entry.Key {
			continue
		}
		cur := &st.entries[i]
		if entry.Title != "" {
			cur.Title = entry.Title
		}
		if entry.Project != "" {
			cur.Project = entry.Project
		}
		if entry.OpenMode != "" {
			cur.OpenMode = entry.OpenMode
		}
		if entry.Kind != "" {
			cur.Kind = entry.Kind
		}
		cur.URL = entry.URL
		cur.Path = entry.Path
		if bumpVisit {
			cur.VisitedAt = entry.VisitedAt
			cur.Visits++
		}
		sortAndTrimWebHistory(&st.entries)
		a.saveWebHistory()
		return
	}
	if entry.Visits <= 0 {
		entry.Visits = 1
	}
	st.entries = append(st.entries, entry)
	sortAndTrimWebHistory(&st.entries)
	a.saveWebHistory()
}

func (a *app) isWebURLStarred(rawURL string) bool {
	key, _, _, _, ok := webHistoryTargetForURL(rawURL)
	if !ok {
		return false
	}
	return a.isWebHistoryKeyStarred(key)
}

func (a *app) isLocalHTMLStarred(path string) bool {
	if a.remoteHost() {
		return false
	}
	key, _, _, ok := webHistoryTargetForLocalHTML(path)
	if !ok {
		return false
	}
	return a.isWebHistoryKeyStarred(key)
}

func (a *app) isWebHistoryKeyStarred(key string) bool {
	if key == "" {
		return false
	}
	st := a.webHistory()
	for _, e := range st.entries {
		if e.Key == key {
			return e.Starred
		}
	}
	return false
}

func (a *app) toggleWebURLStar(rawURL, title string, w *workspace) bool {
	key, kind, cleanURL, localPath, ok := webHistoryTargetForURL(rawURL)
	if !ok {
		return false
	}
	st := a.webHistory()
	for i := range st.entries {
		if st.entries[i].Key == key {
			st.entries[i].Starred = !st.entries[i].Starred
			if title := trimWebHistoryTitle(title); title != "" && st.entries[i].Title == "" {
				st.entries[i].Title = title
			}
			sortAndTrimWebHistory(&st.entries)
			a.saveWebHistory()
			return st.entries[i].Starred
		}
	}
	st.entries = append(st.entries, webHistoryEntry{
		Key:       key,
		Kind:      kind,
		OpenMode:  webHistoryOpenWeb,
		URL:       cleanURL,
		Path:      localPath,
		Title:     trimWebHistoryTitle(title),
		Project:   a.webHistoryProjectName(w),
		Starred:   true,
		VisitedAt: time.Now(),
		Visits:    1,
	})
	sortAndTrimWebHistory(&st.entries)
	a.saveWebHistory()
	return true
}

func (a *app) toggleLocalHTMLStar(path, title string, w *workspace) bool {
	if a.remoteHost() {
		return false
	}
	key, cleanURL, cleanPath, ok := webHistoryTargetForLocalHTML(path)
	if !ok {
		return false
	}
	st := a.webHistory()
	for i := range st.entries {
		if st.entries[i].Key == key {
			st.entries[i].Starred = !st.entries[i].Starred
			if title := trimWebHistoryTitle(title); title != "" && st.entries[i].Title == "" {
				st.entries[i].Title = title
			}
			sortAndTrimWebHistory(&st.entries)
			a.saveWebHistory()
			return st.entries[i].Starred
		}
	}
	st.entries = append(st.entries, webHistoryEntry{
		Key:       key,
		Kind:      webHistoryKindHTML,
		OpenMode:  webHistoryOpenPreview,
		URL:       cleanURL,
		Path:      cleanPath,
		Title:     trimWebHistoryTitle(title),
		Project:   a.webHistoryProjectName(w),
		Starred:   true,
		VisitedAt: time.Now(),
		Visits:    1,
	})
	sortAndTrimWebHistory(&st.entries)
	a.saveWebHistory()
	return true
}

func (a *app) toggleWebHistoryStarByKey(key string) bool {
	st := a.webHistory()
	for i := range st.entries {
		if st.entries[i].Key == key {
			st.entries[i].Starred = !st.entries[i].Starred
			starred := st.entries[i].Starred
			sortAndTrimWebHistory(&st.entries)
			a.saveWebHistory()
			return starred
		}
	}
	return false
}

func (a *app) removeWebHistory(key string) {
	st := a.webHistory()
	n := len(st.entries)
	st.entries = slices.DeleteFunc(st.entries, func(e webHistoryEntry) bool { return e.Key == key })
	if len(st.entries) != n {
		a.saveWebHistory()
	}
}

// clearUnstarredWebHistory 清空未星标的历史条目，保留已星标条目。
func (a *app) clearUnstarredWebHistory() {
	st := a.webHistory()
	n := len(st.entries)
	st.entries = slices.DeleteFunc(st.entries, func(e webHistoryEntry) bool { return !e.Starred })
	if len(st.entries) != n {
		a.saveWebHistory()
	}
}

func (a *app) hasUnstarredWebHistory() bool {
	for _, e := range a.webHistory().entries {
		if !e.Starred {
			return true
		}
	}
	return false
}

func (a *app) webHistoryPathMissing(path string) bool {
	if path == "" {
		return false
	}
	st := a.webHistory()
	now := time.Now()
	if st.stats != nil {
		if cached, ok := st.stats[path]; ok && now.Sub(cached.checked) < webHistoryStatTTL {
			return cached.missing
		}
	} else {
		st.stats = make(map[string]webHistoryStat)
	}
	_, err := os.Stat(path)
	missing := err != nil && os.IsNotExist(err)
	st.stats[path] = webHistoryStat{missing: missing, checked: now}
	return missing
}

func (e webHistoryEntry) displayTitle(m locales.Messages) string {
	if e.Title != "" {
		return e.Title
	}
	if e.Path != "" {
		return filepath.Base(e.Path)
	}
	if u, err := url.Parse(e.URL); err == nil && u.Host != "" {
		return u.Host
	}
	return m.WebTabName()
}

func (e webHistoryEntry) displaySubtitle() string {
	if e.Path != "" {
		return shortPath(e.Path)
	}
	return strings.TrimPrefix(strings.TrimPrefix(e.URL, "https://"), "http://")
}

func (e webHistoryEntry) matches(words []string, filter int) bool {
	switch filter {
	case webFilterWeb:
		if e.Kind != webHistoryKindWeb {
			return false
		}
	case webFilterHTML:
		if e.Kind != webHistoryKindHTML {
			return false
		}
	}
	if len(words) == 0 {
		return true
	}
	hay := strings.ToLower(e.Title + "\n" + e.URL + "\n" + e.Path + "\n" + e.Project)
	for _, w := range words {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

func (a *app) filterWebHistory(query string, filter int) (starred, recent []webHistoryEntry) {
	words := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	for _, e := range a.webHistory().entries {
		if !e.matches(words, filter) {
			continue
		}
		if e.Starred {
			starred = append(starred, e)
		} else {
			recent = append(recent, e)
		}
	}
	return starred, recent
}
