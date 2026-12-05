package app

import "slices"

var globalTiles = []string{taskBoardID, historyBoardID, rolesBoardID, skillsBoardID, mobileBoardID}

// 旧磁贴只拆一次：全局入口留在导航顺序里（已移入工作区侧栏的 discussions/chat 自动清理），工作区 id 仍记在 pinnedWorkspaces，界面不再显示。
func migrateNavigation(s *uiState) {
	for _, id := range s.TopTiles {
		if id == "" || id == "discussions" || id == "chat" {
			continue
		}
		dst := &s.PinnedWorkspaces
		if slices.Contains(globalTiles, id) {
			dst = &s.NavigationOrder
		}
		if !slices.Contains(*dst, id) {
			*dst = append(*dst, id)
		}
	}
	s.TopTiles = nil
	s.NavigationOrder = slices.DeleteFunc(s.NavigationOrder, func(id string) bool {
		return id == "discussions" || id == "chat"
	})
}

func (a *app) projectMain(projectID string) string {
	if ws := a.byProject[projectID]; len(ws) > 0 {
		return ws[0].ID
	}
	return ""
}
