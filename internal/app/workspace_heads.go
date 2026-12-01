package app

import (
	"context"
	"sort"
	"sync"
	"time"
)

const workspaceHeadWorkers = 4

type workspaceHead struct {
	path     string
	branch   string
	detached bool
	checked  time.Time
}

type workspaceHeadCache struct {
	mu      sync.Mutex
	paths   map[string]*workspaceHead
	reading map[string]bool // 移除再加回同一路径时，仍共用在途的系统调用。
	pending []*workspaceHead
	workers int
}

// 工作区列表先用常驻进程记下的分支。外接盘或 macOS 文件访问审批可能让 open 一直不返回。
func (c *workspaceHeadCache) apply(ctx context.Context, ws []workspace, read func(string) (string, bool)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	paths := make(map[string]*workspaceHead, len(ws))
	clear(c.pending)
	c.pending = c.pending[:0]
	for i := range ws {
		w := &ws[i]
		if w.Missing || w.Path == "" || len(w.Repos) != 0 {
			continue
		}
		h := paths[w.Path]
		if h == nil {
			h = c.paths[w.Path]
			if h == nil {
				h = &workspaceHead{path: w.Path}
			}
			paths[w.Path] = h
			if !c.reading[w.Path] {
				c.pending = append(c.pending, h)
			}
		}
		if h.branch != "" {
			w.Branch = h.branch
		}
	}
	c.paths = paths
	showBranches(ws, func(path string) (string, bool) {
		if h := paths[path]; h != nil {
			return h.branch, h.detached
		}
		return "", false
	})
	if ctx.Err() != nil || len(c.pending) == 0 {
		return
	}
	if c.reading == nil {
		c.reading = make(map[string]bool)
	}
	// 上轮还没轮到的路径排在已读过的路径前，避免在工作区较多时反复读列表开头。
	sort.SliceStable(c.pending, func(i, j int) bool { return c.pending[i].checked.Before(c.pending[j].checked) })
	for range min(len(c.pending), workspaceHeadWorkers-c.workers) {
		c.workers++
		go c.probe(ctx, read)
	}
}

func (c *workspaceHeadCache) probe(ctx context.Context, read func(string) (string, bool)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer func() { c.workers-- }()
	for len(c.pending) > 0 && ctx.Err() == nil {
		h := c.pending[0]
		c.pending[0] = nil
		c.pending = c.pending[1:]
		c.reading[h.path] = true
		c.mu.Unlock()
		branch, detached := read(h.path)
		c.mu.Lock()
		delete(c.reading, h.path)
		h.branch, h.detached, h.checked = branch, detached, time.Now()
	}
}
