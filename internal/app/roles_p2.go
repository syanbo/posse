package app

import (
	"context"
	"slices"
	"strings"
	"time"

	"posse/internal/errtext"
	"posse/internal/store"
	"posse/locales"
)

const maxSquadRolesUI = 8

type squadFormState struct {
	busy        bool
	seq         uint64
	id          string
	name        string
	desc        string
	modeIdx     int // 0=自由协作 | 1=流水线 | 2=并行对比
	roleIDs     []string
	leadRoleID  string
	autoHandoff bool
	savedSnap   string
	err         string
}

func squadModeIndex(mode string) int {
	switch mode {
	case store.SquadModePipeline:
		return 1
	case store.SquadModeParallel:
		return 2
	default:
		return 0
	}
}

func squadModeFromIndex(idx int) string {
	switch idx {
	case 1:
		return store.SquadModePipeline
	case 2:
		return store.SquadModeParallel
	default:
		return store.SquadModeFree
	}
}

func squadModeLabel(m locales.Messages, mode string) string {
	switch mode {
	case store.SquadModePipeline:
		return m.RolesSquadModePipeline()
	case store.SquadModeParallel:
		return m.RolesSquadModeParallel()
	default:
		return m.RolesSquadModeFree()
	}
}

func appendRoleMemoryNote(existing, draft string) string {
	note := strings.TrimSpace(draft)
	if note == "" {
		return existing
	}
	if !strings.HasPrefix(note, "- ") && !strings.HasPrefix(note, "* ") {
		note = "- " + note
	}
	cur := strings.TrimSpace(existing)
	if cur == "" {
		return note
	}
	return cur + "\n" + note
}

// --- 小队模板数据与动作

func (a *app) loadSquads() {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || a.remoteHost() {
		return
	}
	if owner.roles.squadsLoading {
		owner.roles.squadsReload = true
		return
	}
	owner.roles.squadsLoading = true
	owner.roles.squadsReload = false
	owner.roles.squadsSeq++
	seq := owner.roles.squadsSeq
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out struct {
			Squads []store.Squad `json:"squads"`
		}
		err := client.Call(ctx, "squad.list", nil, &out)
		cancel()
		owner.update(func() {
			if owner.roles.squadsSeq != seq {
				return
			}
			owner.roles.squadsLoading = false
			owner.roles.squadsLoaded = true
			if err == nil {
				owner.roles.squads = out.Squads
				if owner.rolesWindowOpen() {
					owner.ensureRolesSelection()
				}
			}
			owner.invalidateRolesWindow()
			if owner.roles.squadsReload {
				owner.roles.squadsReload = false
				owner.loadSquads()
			}
		})
	}()
}

func (a *app) saveSquadForm() {
	owner := a.rolesOwner()
	sf := &owner.roles.squadForm
	if sf.busy || owner.c == nil {
		return
	}
	sf.busy = true
	sf.err = ""
	sf.seq++
	seq := sf.seq
	mode := squadModeFromIndex(sf.modeIdx)
	params := map[string]any{
		"id":          sf.id,
		"name":        strings.TrimSpace(sf.name),
		"description": strings.TrimSpace(sf.desc),
		"mode":        mode,
		"roleIds":     slices.Clone(sf.roleIDs),
		"leadRoleId":  sf.leadRoleID,
		"autoHandoff": sf.autoHandoff && mode == store.SquadModePipeline,
	}
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var saved store.Squad
		err := client.Call(ctx, "squad.save", params, &saved)
		cancel()
		owner.update(func() {
			if owner.roles.squadForm.seq != seq {
				return
			}
			owner.roles.squadForm.busy = false
			if err != nil {
				owner.roles.squadForm.err = errtext.Text(err)
				owner.invalidateRolesWindow()
				return
			}
			owner.roles.squadForm.err = ""
			owner.roles.squadForm.id = saved.ID
			owner.roles.squadForm.savedSnap = snapshotSquadForm(&owner.roles.squadForm)
			if saved.ID != "" {
				if idx := slices.IndexFunc(owner.roles.squads, func(x store.Squad) bool { return x.ID == saved.ID }); idx >= 0 {
					owner.roles.squads[idx] = saved
				} else {
					owner.roles.squads = append(owner.roles.squads, saved)
				}
				owner.rolesWin.selectedSquadID = saved.ID
			}
			owner.loadSquads()
			owner.refreshSelectedRoleUsage()
			owner.invalidateAllWindows()
		})
	}()
}

func (a *app) deleteSquad(id string) {
	owner := a.rolesOwner()
	if owner.roles.busy || owner.c == nil {
		return
	}
	owner.roles.busy = true
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := client.Call(ctx, "squad.delete", map[string]string{"id": id}, nil)
		cancel()
		owner.update(func() {
			owner.roles.busy = false
			if err != nil {
				owner.roles.err = errtext.Text(err)
				owner.invalidateRolesWindow()
				return
			}
			owner.roles.err = ""
			owner.roles.squads = slices.DeleteFunc(owner.roles.squads, func(x store.Squad) bool { return x.ID == id })
			if owner.rolesWin.selectedSquadID == id {
				owner.rolesWin.selectedSquadID = ""
				owner.roles.squadForm.savedSnap = ""
				owner.ensureRolesSelection()
			}
			owner.loadSquads()
			owner.refreshSelectedRoleUsage()
			owner.invalidateAllWindows()
		})
	}()
}

func (a *app) importSquadPresets(m locales.Messages) {
	owner := a.rolesOwner()
	if owner.roles.busy || owner.c == nil {
		return
	}
	owner.roles.busy = true
	presets := []map[string]any{
		{
			"name":        m.RolesSquadPresetPipelineName(),
			"description": m.RolesSquadPresetPipelineDesc(),
			"mode":        store.SquadModePipeline,
		},
		{
			"name":        m.RolesSquadPresetReviewName(),
			"description": m.RolesSquadPresetReviewDesc(),
			"mode":        store.SquadModeParallel,
		},
	}
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out struct {
			Added  []store.Squad `json:"added"`
			Squads []store.Squad `json:"squads"`
		}
		err := client.Call(ctx, "squad.presets", map[string]any{"squads": presets}, &out)
		cancel()
		owner.update(func() {
			owner.roles.busy = false
			if err != nil {
				owner.roles.err = errtext.Text(err)
				owner.invalidateRolesWindow()
				return
			}
			owner.roles.err = ""
			owner.roles.squadsSeq++
			owner.roles.squadsLoading = false
			owner.roles.squadsReload = false
			owner.roles.squads = out.Squads
			owner.roles.squadsLoaded = true
			if len(out.Added) > 0 {
				owner.roles.notice = m.RolesSquadPresetsAdded(len(out.Added))
			} else {
				owner.roles.notice = m.RolesSquadPresetsAllExist()
			}
			owner.roles.noticeUntil = time.Now().Add(4 * time.Second)
			owner.ensureRolesSelection()
			owner.invalidateRolesWindow()
		})
	}()
}

func (a *app) launchSquad(sq store.Squad, wsID string, isolateWorktrees bool) {
	owner := a.rolesOwner()
	if owner.roles.busy || owner.c == nil || wsID == "" {
		return
	}
	owner.roles.busy = true
	owner.roles.err = ""
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		var out struct {
			Discussion store.Discussion `json:"discussion"`
		}
		err := client.Call(ctx, "squad.launch", map[string]any{
			"id":               sq.ID,
			"workspace":        wsID,
			"isolateWorktrees": isolateWorktrees,
		}, &out)
		cancel()
		owner.update(func() {
			owner.roles.busy = false
			if err != nil {
				owner.roles.err = errtext.Text(err)
				owner.invalidateRolesWindow()
				return
			}
			owner.refresh()
			if out.Discussion.Key != "" {
				owner.openDiscussion(out.Discussion.Key)
				owner.focusMainWindow()
			}
			owner.refreshSelectedRoleUsage()
			owner.invalidateAllWindows()
		})
	}()
}
