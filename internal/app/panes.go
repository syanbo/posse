package app

import "slices"

// live 报告 v 还接入着：既涵盖主工作区面板（a.panes），也涵盖机器人/群聊内嵌原始终端子标签（a.disc.termViews）。
// 回调和后台任务回来时用它判断还能不能动 v。
func (a *app) live(v *termView) bool {
	if v == nil || !v.current() {
		return false
	}
	if slices.Contains(a.panes[:], v) {
		return true
	}
	return a.disc.termViews != nil && a.disc.termViews[v.id] == v
}

func (v *termView) current() bool {
	return v.request.app == nil || v.request.current()
}

func (a *app) rememberFind(v *termView) {
	if v.find.open || v.find.query != "" {
		if a.carryFind == nil {
			a.carryFind = map[string]termFind{}
		}
		a.carryFind[v.id] = v.find
	}
}

// showing 报告终端正接入在主区域的某一格里。
func (a *app) showing(id string) bool {
	for _, v := range a.panes {
		if v != nil && v.id == id {
			return true
		}
	}
	return false
}

func (a *app) eachPane(fn func(v *termView)) {
	for _, v := range a.panes {
		if v != nil {
			fn(v)
		}
	}
}

// paneMatchesGen 核对已接入视图的运行代次是否仍与当前终端列表一致；
// 同 ID 的自然退出固定终端被手机或另一端原地恢复出新代次时返回 false，促使桌面断开旧连接并重新接入。
func (a *app) paneMatchesGen(v *termView, id string) bool {
	w, t := a.findTerminal(id)
	if v.conn != nil && v.conn.OpenErr() != nil {
		// 目录仍缺失时复用失败视图静默占位；一旦目录重定位或恢复，放行重建连接。
		return w != nil && w.Missing
	}
	if t == nil {
		return true
	}
	got := v.runGen
	if v.conn != nil {
		if cg := v.conn.RunGen(); cg != 0 {
			got = cg
		}
	}
	if t.RunGen != 0 && got != 0 {
		return got == t.RunGen
	}
	if v.conn != nil {
		if exited, _ := v.conn.Exited(); exited && t.Running {
			return false
		}
	}
	return true
}

// ensurePanes 让各格接入的终端与 ids 一致：换掉的断开（释放界面侧内存），接入新的；
// 同一个终端换到另一格时沿用原来的视图，不重新接入。
func (a *app) ensurePanes(ids [maxColumns]string) {
	old := a.panes
	var next [maxColumns]*termView
	for i, id := range ids {
		for j, v := range old {
			if id != "" && v != nil && v.id == id && v.current() && a.paneMatchesGen(v, id) {
				next[i], old[j] = v, nil
				break
			}
		}
	}
	for _, v := range old {
		if v != nil {
			if (!v.current() || !a.paneMatchesGen(v, v.id)) && slices.Contains(ids[:], v.id) {
				a.rememberFind(v)
			}
			v.term.Close()
			a.dropPaneState(v.id)
		}
	}
	for i, id := range ids {
		if id != "" && next[i] == nil {
			if next[i] = a.attachView(id); next[i] != nil {
				delete(a.carryFind, id)
			}
		}
	}
	a.panes = next
}

// dropPaneState 放掉只对断开的那个终端有用的界面状态：它里面链接的卡片和图片预览。别的格的不动。
func (a *app) dropPaneState(id string) {
	if a.linkCard != nil && (a.linkCard.term == id || a.linkCard.term == "") {
		a.linkCard = nil
	}
	if a.hoverTerm == id {
		a.hoverImage, a.hoverTerm, a.previews, a.hoverInfo = "", "", nil, nil
	}
	a.pauseCardView(id)
}
